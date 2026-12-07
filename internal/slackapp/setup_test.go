package slackapp

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"
	"github.com/joho/godotenv"
)

// memStore is an in-memory Store.
type memStore struct {
	mu     sync.Mutex
	values map[string]string
	err    error
}

func (m *memStore) Get(_ context.Context, name string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.values[name], m.err
}

func (m *memStore) Save(_ context.Context, values map[string]string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return m.err
	}
	if m.values == nil {
		m.values = map[string]string{}
	}
	maps.Copy(m.values, values)
	return nil
}

// fakeAPI is a fake Slack API.
type fakeAPI struct {
	created   int
	manifests []json.RawMessage
	icons     int
	team      string
	createErr error
}

func (f *fakeAPI) CreateApp(_ context.Context, token string, manifest json.RawMessage) (CreatedApp, error) {
	if f.createErr != nil {
		return CreatedApp{}, f.createErr
	}
	f.created++
	f.manifests = append(f.manifests, manifest)
	return CreatedApp{
		AppID:         "A1",
		ClientID:      "123.456",
		ClientSecret:  strings.Repeat("c", 32),
		SigningSecret: strings.Repeat("s", 32),
	}, nil
}

func (f *fakeAPI) SetIcon(context.Context, string, string, []byte) error {
	f.icons++
	return nil
}

func (f *fakeAPI) ExchangeCode(_ context.Context, clientID, clientSecret, code, redirectURI string) (Installation, error) {
	if clientID != "123.456" || clientSecret != strings.Repeat("c", 32) || code != "the-code" ||
		redirectURI != "https://ops.example.com/prod/slack/oauth/callback" {
		return Installation{}, errors.New("bad exchange")
	}
	team := f.team
	if team == "" {
		team = "T1"
	}
	return Installation{BotToken: "xoxb-1", TeamID: team, TeamName: "Acme", AppID: "A1", UserID: "U0INSTALLER"}, nil
}

type setupHarness struct {
	h         *Handler
	store     *memStore
	api       *fakeAPI
	installed int
	cookies   map[string]*http.Cookie
}

func newSetup(t *testing.T) *setupHarness {
	t.Helper()
	s := &setupHarness{store: &memStore{}, api: &fakeAPI{}, cookies: map[string]*http.Cookie{}}
	h, err := New(Options{
		Name:        "GitHub Ops",
		Command:     "/github-ops",
		BasePath:    "/prod",
		Store:       s.store,
		API:         s.api,
		Icon:        []byte("png"),
		Logger:      slog.New(slog.DiscardHandler),
		OnInstalled: func(context.Context) { s.installed++ },
		Channels:    func() []string { return []string{"C0OPS"} },
	})
	if err != nil {
		t.Fatal(err)
	}
	s.h = h
	return s
}

// do sends a request as a browser behind an https proxy would, keeping
// cookies between requests.
func (s *setupHarness) do(t *testing.T, method, target string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if form != nil {
		req = httptest.NewRequestWithContext(context.Background(), method, target, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		req = httptest.NewRequestWithContext(context.Background(), method, target, nil)
	}
	req.Host = "ops.example.com"
	req.Header.Set("X-Forwarded-Proto", "https")
	for _, c := range s.cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	s.h.ServeHTTP(rec, req)
	for _, c := range rec.Result().Cookies() {
		s.cookies[c.Name] = c
	}
	return rec
}

func (s *setupHarness) csrf(t *testing.T) string {
	t.Helper()
	c, ok := s.cookies["__Host-"+csrfCookie]
	if !ok {
		t.Fatal("no csrf cookie")
	}
	if !c.Secure || !c.HttpOnly || c.Path != "/" {
		t.Errorf("csrf cookie = %+v", c)
	}
	return c.Value
}

func TestSetup_CreateInstallFinish(t *testing.T) {
	s := newSetup(t)

	rec := s.do(t, http.MethodGet, PathSetup, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Create the Slack app") ||
		!strings.Contains(rec.Body.String(), `action="/prod/slack/setup"`) {
		t.Fatalf("setup page: %d %s", rec.Code, rec.Body)
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "form-action 'self'") {
		t.Errorf("csp = %q", csp)
	}
	csrf := s.csrf(t)

	// the form must carry the cookie's token
	rec = s.do(t, http.MethodPost, PathSetup, url.Values{"csrf": {"forged"}, "action": {"create"}, "config_token": {"xoxe.xoxp-1"}})
	if rec.Code != http.StatusBadRequest || s.api.created != 0 {
		t.Fatalf("forged form: %d, created %d", rec.Code, s.api.created)
	}
	rec = s.do(t, http.MethodPost, PathSetup, url.Values{"csrf": {csrf}, "action": {"create"}, "config_token": {"xoxb-1"}})
	if !strings.Contains(rec.Body.String(), "start with xoxe") {
		t.Errorf("wrong token kind: %s", rec.Body)
	}

	rec = s.do(t, http.MethodPost, PathSetup, url.Values{"csrf": {csrf}, "action": {"create"}, "config_token": {"xoxe.xoxp-1"}})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "https://ops.example.com/prod/slack/setup?done=created" {
		t.Fatalf("create: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if s.api.created != 1 || s.api.icons != 1 || s.store.values[EnvSigningSecret] == "" || s.store.values[EnvClientID] != "123.456" {
		t.Fatalf("created %d, icons %d, store %v", s.api.created, s.api.icons, s.store.values)
	}
	if m := string(s.api.manifests[0]); !strings.Contains(m, "https://ops.example.com/prod/slack/commands") ||
		!strings.Contains(m, `"command":"/github-ops"`) {
		t.Errorf("manifest = %s", m)
	}

	// a second click doesn't create another app
	rec = s.do(t, http.MethodPost, PathSetup, url.Values{"csrf": {csrf}, "action": {"create"}, "config_token": {"xoxe.xoxp-1"}})
	if !strings.HasSuffix(rec.Header().Get("Location"), "done=existing") || s.api.created != 1 {
		t.Errorf("second create: %s, created %d", rec.Header().Get("Location"), s.api.created)
	}

	rec = s.do(t, http.MethodGet, PathSetup+"?done=created", nil)
	if !strings.Contains(rec.Body.String(), "Install to Slack") || !strings.Contains(rec.Body.String(), "The Slack app is created") {
		t.Errorf("install page: %s", rec.Body)
	}

	rec = s.do(t, http.MethodGet, PathOAuthInstall, nil)
	loc, err := url.Parse(rec.Header().Get("Location"))
	if rec.Code != http.StatusSeeOther || err != nil || loc.Host != "slack.com" {
		t.Fatalf("install: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	q := loc.Query()
	if q.Get("client_id") != "123.456" || q.Get("scope") != "chat:write,chat:write.public,commands,users:read,users:read.email" ||
		q.Get("redirect_uri") != "https://ops.example.com/prod/slack/oauth/callback" {
		t.Errorf("authorize query = %v", q)
	}
	state := q.Get("state")

	rec = s.do(t, http.MethodGet, PathOAuthCallback+"?code=the-code&state=wrong", nil)
	if !strings.Contains(rec.Body.String(), "expired") || s.store.values[EnvToken] != "" {
		t.Fatalf("wrong state: %s", rec.Body)
	}
	rec = s.do(t, http.MethodGet, PathOAuthCallback+"?code=the-code&state="+state, nil)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "Installed in Acme") || !strings.Contains(body, "U0INSTALLER") ||
		!strings.Contains(body, "https://app.slack.com/client/T1/C0OPS") {
		t.Fatalf("callback: %d %s", rec.Code, body)
	}
	if s.store.values[EnvToken] != "xoxb-1" || s.store.values[EnvTeam] != "T1|Acme" || s.installed != 1 {
		t.Errorf("store %v, installed %d", s.store.values, s.installed)
	}

	// once installed, the credentials can't be replaced
	rec = s.do(t, http.MethodPost, PathSetup, url.Values{
		"csrf": {csrf}, "action": {"credentials"},
		"client_id": {"9.9"}, "client_secret": {strings.Repeat("a", 32)}, "signing_secret": {strings.Repeat("b", 32)},
	})
	if !strings.Contains(rec.Body.String(), "already installed") || s.store.values[EnvClientID] != "123.456" {
		t.Errorf("replace after install: %s", rec.Body)
	}

	// nor moved to another workspace
	s.api.team = "T2"
	rec = s.do(t, http.MethodGet, PathOAuthInstall, nil)
	loc, _ = url.Parse(rec.Header().Get("Location"))
	rec = s.do(t, http.MethodGet, PathOAuthCallback+"?code=the-code&state="+loc.Query().Get("state"), nil)
	if !strings.Contains(rec.Body.String(), "already installed in Acme") || s.store.values[EnvTeam] != "T1|Acme" {
		t.Errorf("other workspace: %s", rec.Body)
	}
}

func TestSetup_Credentials(t *testing.T) {
	s := newSetup(t)
	s.do(t, http.MethodGet, PathSetup, nil)
	csrf := s.csrf(t)

	rec := s.do(t, http.MethodPost, PathSetup, url.Values{"csrf": {csrf}, "action": {"credentials"}, "client_id": {"x"}})
	if !strings.Contains(rec.Body.String(), "don&#39;t look like Slack credentials") {
		t.Errorf("bad credentials: %s", rec.Body)
	}
	rec = s.do(t, http.MethodPost, PathSetup, url.Values{
		"csrf": {csrf}, "action": {"credentials"},
		"client_id": {"1.2"}, "client_secret": {strings.Repeat("a", 32)}, "signing_secret": {strings.Repeat("b", 32)},
	})
	if !strings.HasSuffix(rec.Header().Get("Location"), "done=credentials") || s.store.values[EnvSigningSecret] != strings.Repeat("b", 32) {
		t.Errorf("credentials: %s, store %v", rec.Header().Get("Location"), s.store.values)
	}
}

func TestSetup_Errors(t *testing.T) {
	s := newSetup(t)
	s.do(t, http.MethodGet, PathSetup, nil)
	csrf := s.csrf(t)

	s.api.createErr = errors.New("invalid_manifest")
	rec := s.do(t, http.MethodPost, PathSetup, url.Values{"csrf": {csrf}, "action": {"create"}, "config_token": {"xoxe.xoxp-1"}})
	if !strings.Contains(rec.Body.String(), "invalid_manifest") {
		t.Errorf("create error: %s", rec.Body)
	}

	// store failures don't show their details
	s.store.err = errors.New("AccessDeniedException: arn:aws:iam::123")
	rec = s.do(t, http.MethodGet, PathSetup, nil)
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "AccessDenied") {
		t.Errorf("store error: %d %s", rec.Code, rec.Body)
	}

	if rec := s.do(t, http.MethodGet, "/slack/other", nil); rec.Code != http.StatusNotFound {
		t.Errorf("unknown path: %d", rec.Code)
	}
}

func TestSetup_BaseURL(t *testing.T) {
	h, err := New(Options{Store: &memStore{}, API: &fakeAPI{}, BasePath: "/prod"})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, PathSetup, nil)
	req.Host = "localhost:8080"
	if got := h.baseURL(req); got != "http://localhost:8080/prod" {
		t.Errorf("baseURL = %q", got)
	}
	req.Header.Set("X-Forwarded-Proto", "https, http")
	if got := h.baseURL(req); got != "https://localhost:8080/prod" {
		t.Errorf("baseURL behind a proxy = %q", got)
	}

	h, _ = New(Options{Store: &memStore{}, API: &fakeAPI{}, PublicURL: "https://ops.example.com/prod/"})
	if got := h.baseURL(req); got != "https://ops.example.com/prod" {
		t.Errorf("baseURL with a public url = %q", got)
	}
}

func TestManifest(t *testing.T) {
	var m struct {
		Features struct {
			SlashCommands []struct {
				Command string `json:"command"`
				URL     string `json:"url"`
			} `json:"slash_commands"`
			AppHome struct {
				MessagesTab         bool `json:"messages_tab_enabled"`
				MessagesTabReadOnly bool `json:"messages_tab_read_only_enabled"`
			} `json:"app_home"`
		} `json:"features"`
		OAuth struct {
			RedirectURLs []string `json:"redirect_urls"`
			Scopes       struct {
				Bot []string `json:"bot"`
			} `json:"scopes"`
		} `json:"oauth_config"`
	}
	if err := json.Unmarshal(Manifest("Ops", "/ops", "https://ops.example.com/"), &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Features.SlashCommands) != 1 || m.Features.SlashCommands[0].Command != "/ops" ||
		m.Features.SlashCommands[0].URL != "https://ops.example.com/slack/commands" {
		t.Errorf("slash commands = %+v", m.Features.SlashCommands)
	}
	if len(m.OAuth.RedirectURLs) != 1 || m.OAuth.RedirectURLs[0] != "https://ops.example.com/slack/oauth/callback" ||
		strings.Join(m.OAuth.Scopes.Bot, ",") != strings.Join(BotScopes, ",") {
		t.Errorf("oauth = %+v", m.OAuth)
	}
	if !m.Features.AppHome.MessagesTab || !m.Features.AppHome.MessagesTabReadOnly {
		t.Errorf("app home = %+v, want a read-only messages tab for direct messages", m.Features.AppHome)
	}
}

// TestManifestMatchesAsset keeps the manifest in assets/slack, for creating
// the app by hand, the same as the one the setup page uses, apart from its
// example URLs.
func TestManifestMatchesAsset(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "assets", "slack", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var asset, generated map[string]any
	if err := json.Unmarshal(raw, &asset); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(Manifest("GitHub Ops", "/github-ops", "https://github-ops.example.com"), &generated); err != nil {
		t.Fatal(err)
	}
	want, _ := json.Marshal(generated)
	got, _ := json.Marshal(asset)
	if string(got) != string(want) {
		t.Errorf("assets/slack/manifest.json differs from the generated manifest:\nasset:     %s\ngenerated: %s", got, want)
	}
}

func TestEnvFileStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	original := "# github app\nGITHUB_APP_ID=1\nAPP_SLACK_TOKEN=old # inline\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	s := NewEnvFileStore(path)
	ctx := context.Background()
	if err := s.Save(ctx, map[string]string{EnvToken: "xoxb-new", EnvTeam: `T1|Acme "Ops" $HOME #1`}); err != nil {
		t.Fatal(err)
	}
	if v, err := s.Get(ctx, EnvTeam); err != nil || v != `T1|Acme "Ops" $HOME #1` {
		t.Errorf("Get(team) = %q, %v", v, err)
	}
	values, err := godotenv.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if values["GITHUB_APP_ID"] != "1" || values[EnvToken] != "xoxb-new" {
		t.Errorf("file values = %v", values)
	}
	b, _ := os.ReadFile(path)
	if !strings.HasPrefix(string(b), "# github app\nGITHUB_APP_ID=1\n") || strings.Count(string(b), EnvToken) != 1 {
		t.Errorf("file = %q", b)
	}

	if v, err := NewEnvFileStore(filepath.Join(t.TempDir(), "missing")).Get(ctx, EnvToken); err != nil || v != "" {
		t.Errorf("missing file: %q, %v", v, err)
	}
}

type fakeSSM struct {
	puts   []*ssm.PutParameterInput
	params map[string]string
}

func (f *fakeSSM) GetParameter(_ context.Context, in *ssm.GetParameterInput, _ ...func(*ssm.Options)) (*ssm.GetParameterOutput, error) {
	v, ok := f.params[aws.ToString(in.Name)]
	if !ok {
		return nil, &ssmtypes.ParameterNotFound{}
	}
	return &ssm.GetParameterOutput{Parameter: &ssmtypes.Parameter{Value: aws.String(v)}}, nil
}

func (f *fakeSSM) PutParameter(_ context.Context, in *ssm.PutParameterInput, _ ...func(*ssm.Options)) (*ssm.PutParameterOutput, error) {
	f.puts = append(f.puts, in)
	if f.params == nil {
		f.params = map[string]string{}
	}
	f.params[aws.ToString(in.Name)] = aws.ToString(in.Value)
	return &ssm.PutParameterOutput{}, nil
}

func TestSSMStore(t *testing.T) {
	client := &fakeSSM{}
	s, err := NewSSMStore(context.Background(), "/ops", "alias/ops", client)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if v, err := s.Get(ctx, EnvToken); err != nil || v != "" {
		t.Fatalf("missing parameter: %q, %v", v, err)
	}
	if err := s.Save(ctx, map[string]string{EnvToken: "xoxb-1", EnvTeam: "T1|Acme"}); err != nil {
		t.Fatal(err)
	}
	for _, in := range client.puts {
		name := aws.ToString(in.Name)
		secure := in.Type == ssmtypes.ParameterTypeSecureString
		switch name {
		case "/ops/" + EnvToken:
			if !secure || aws.ToString(in.KeyId) != "alias/ops" || !aws.ToBool(in.Overwrite) {
				t.Errorf("token parameter = %+v", in)
			}
		case "/ops/" + EnvTeam:
			if secure || in.KeyId != nil {
				t.Errorf("team parameter = %+v", in)
			}
		default:
			t.Errorf("unexpected parameter %s", name)
		}
	}
	if v, err := s.Get(ctx, EnvToken); err != nil || v != "xoxb-1" {
		t.Errorf("Get = %q, %v", v, err)
	}
}
