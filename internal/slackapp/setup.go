package slackapp

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
)

// slackAuthorizeURL is where the OAuth install starts.
const slackAuthorizeURL = "https://slack.com/oauth/v2/authorize"

var (
	clientIDPattern = regexp.MustCompile(`^[0-9]+\.[0-9]+$`)
	secretPattern   = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// Options configures the setup Handler.
type Options struct {
	// Name and Command are the app's name and slash command.
	Name    string
	Command string
	// PublicURL is the service's external URL, including its base path.
	// When empty, it is derived from each request and BasePath.
	PublicURL string
	BasePath  string
	Store     Store
	API       API
	// Icon is the app's icon, a PNG of 512 to 2000 pixels a side.
	Icon   []byte
	Logger *slog.Logger
	// OnInstalled runs after the bot token is saved, to load it.
	OnInstalled func(ctx context.Context)
	// Channels returns the channel IDs the app posts in, when they are
	// known.
	Channels func() []string
}

// Handler serves the setup pages. Like the GitHub App installer, it is
// meant to be enabled only until the app is installed. Until then, anyone
// who can reach it can create and install the app, so the installed app's
// credentials are never replaced, and it can't be moved to another
// workspace.
type Handler struct {
	opts Options
	// mu makes app creation one at a time, so a double click creates one
	// app
	mu sync.Mutex
}

// New creates a Handler.
func New(opts Options) (*Handler, error) {
	if opts.Store == nil || opts.API == nil {
		return nil, errors.New("slack setup needs a credential store and the slack api")
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	opts.PublicURL = strings.TrimRight(opts.PublicURL, "/")
	return &Handler{opts: opts}, nil
}

// ServeHTTP serves the setup paths, which are relative to the base path.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	get := r.Method == http.MethodGet || r.Method == http.MethodHead
	switch {
	case r.URL.Path == PathSetup && get:
		notice := setupNotices[r.URL.Query().Get("done")]
		h.page(w, r, pageState{notice: notice})
	case r.URL.Path == PathSetup && r.Method == http.MethodPost:
		h.submit(w, r)
	case r.URL.Path == PathOAuthInstall && get:
		h.install(w, r)
	case r.URL.Path == PathOAuthCallback && get:
		h.callback(w, r)
	default:
		http.NotFound(w, r)
	}
}

// setupNotices are shown after a form redirects back to the page.
var setupNotices = map[string]string{
	"created":     "The Slack app is created. Install it to finish.",
	"credentials": "The credentials are saved. Install the app to finish.",
	"existing":    "This deployment already has a Slack app, so no new one was created. Install it below.",
}

// status is how far setup has got.
type status struct {
	HasApp    bool
	Installed bool
	TeamID    string
	TeamName  string
}

func (h *Handler) status(ctx context.Context) (status, error) {
	var st status
	values := make(map[string]string)
	for _, name := range []string{EnvSigningSecret, EnvClientID, EnvClientSecret, EnvToken, EnvTeam} {
		v, err := h.opts.Store.Get(ctx, name)
		if err != nil {
			return st, err
		}
		values[name] = v
	}
	st.HasApp = values[EnvSigningSecret] != "" && values[EnvClientID] != "" && values[EnvClientSecret] != ""
	st.Installed = values[EnvToken] != ""
	st.TeamID, st.TeamName, _ = strings.Cut(values[EnvTeam], "|")
	return st, nil
}

// baseURL is the service's external URL, including its base path.
func (h *Handler) baseURL(r *http.Request) string {
	if h.opts.PublicURL != "" {
		return h.opts.PublicURL
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if proto := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0]); proto == "https" || proto == "http" {
		scheme = proto
	}
	return scheme + "://" + r.Host + h.opts.BasePath
}

// Cookies are host-only and, over https, Secure with the __Host- prefix.
// Over http, as in local tests, browsers drop Secure cookies.
func cookieName(base, name string) string {
	if strings.HasPrefix(base, "https://") {
		return "__Host-" + name
	}
	return name
}

func setCookie(w http.ResponseWriter, base, name, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:     cookieName(base, name),
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		Secure:   strings.HasPrefix(base, "https://"),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

func cookieValue(r *http.Request, base, name string) string {
	c, err := r.Cookie(cookieName(base, name))
	if err != nil {
		return ""
	}
	return c.Value
}

func equal(a, b string) bool {
	return a != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func redirect(w http.ResponseWriter, to string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Location", to)
	w.WriteHeader(http.StatusSeeOther)
}

const (
	csrfCookie  = "github_ops_slack_csrf"
	stateCookie = "github_ops_slack_state"
)

// submit creates the app from a configuration token, or saves the
// credentials of an app created by hand.
func (h *Handler) submit(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	base := h.baseURL(r)
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		h.page(w, r, pageState{err: "The form couldn't be read. Load the page again and retry."})
		return
	}
	if !equal(cookieValue(r, base, csrfCookie), r.PostForm.Get("csrf")) {
		h.page(w, r, pageState{err: "This form expired. Load the page again and retry."})
		return
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	st, err := h.status(ctx)
	if err != nil {
		h.storeError(w, r, err)
		return
	}
	if st.Installed {
		h.page(w, r, pageState{err: "The app is already installed, so its credentials can't be replaced here."})
		return
	}

	var app CreatedApp
	done := "credentials"
	switch r.PostForm.Get("action") {
	case "create":
		token := strings.TrimSpace(r.PostForm.Get("config_token"))
		if !strings.HasPrefix(token, "xoxe") {
			h.page(w, r, pageState{err: "That isn't an app configuration token. They start with xoxe."})
			return
		}
		// a second click or a stale tab must not create a second app
		if st.HasApp {
			redirect(w, base+PathSetup+"?done=existing")
			return
		}
		created, err := h.opts.API.CreateApp(ctx, token, Manifest(h.opts.Name, h.opts.Command, base))
		if err != nil {
			h.opts.Logger.WarnContext(ctx, "failed to create slack app", "error", err.Error())
			h.page(w, r, pageState{err: fmt.Sprintf("Slack didn't create the app: %s. Generate a fresh token and try again, or create the app yourself below.", err)})
			return
		}
		app, done = created, "created"
		// the icon is cosmetic, so setup goes on without it
		if len(h.opts.Icon) > 0 {
			if err := h.opts.API.SetIcon(ctx, token, created.AppID, h.opts.Icon); err != nil {
				h.opts.Logger.WarnContext(ctx, "failed to set slack app icon", "app_id", created.AppID, "error", err.Error())
			}
		}
	case "credentials":
		app = CreatedApp{
			ClientID:      strings.TrimSpace(r.PostForm.Get("client_id")),
			ClientSecret:  strings.TrimSpace(r.PostForm.Get("client_secret")),
			SigningSecret: strings.TrimSpace(r.PostForm.Get("signing_secret")),
		}
		if !clientIDPattern.MatchString(app.ClientID) || !secretPattern.MatchString(app.ClientSecret) || !secretPattern.MatchString(app.SigningSecret) {
			h.page(w, r, pageState{err: "Those don't look like Slack credentials. Copy the Client ID, Client Secret, and Signing Secret from Basic Information, under App Credentials."})
			return
		}
	default:
		h.page(w, r, pageState{err: "Unknown action."})
		return
	}

	err = h.opts.Store.Save(ctx, map[string]string{
		EnvSigningSecret: app.SigningSecret,
		EnvClientID:      app.ClientID,
		EnvClientSecret:  app.ClientSecret,
	})
	if err != nil {
		h.storeError(w, r, err)
		return
	}
	h.opts.Logger.InfoContext(ctx, "slack app credentials saved", "app_id", app.AppID)
	redirect(w, base+PathSetup+"?done="+done)
}

// install starts Slack's OAuth install.
func (h *Handler) install(w http.ResponseWriter, r *http.Request) {
	base := h.baseURL(r)
	clientID, err := h.opts.Store.Get(r.Context(), EnvClientID)
	if err != nil {
		h.storeError(w, r, err)
		return
	}
	if clientID == "" {
		redirect(w, base+PathSetup)
		return
	}
	state := rand.Text()
	setCookie(w, base, stateCookie, state, 600)
	q := url.Values{
		"client_id":    {clientID},
		"scope":        {strings.Join(BotScopes, ",")},
		"redirect_uri": {base + PathOAuthCallback},
		"state":        {state},
	}
	redirect(w, slackAuthorizeURL+"?"+q.Encode())
}

// callback finishes the OAuth install and saves the bot token.
func (h *Handler) callback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	base := h.baseURL(r)
	q := r.URL.Query()
	if e := q.Get("error"); e != "" {
		h.page(w, r, pageState{err: fmt.Sprintf("Slack didn't install the app (%s). Try Install again.", e)})
		return
	}
	if !equal(cookieValue(r, base, stateCookie), q.Get("state")) {
		h.page(w, r, pageState{err: "This install link expired or came from another browser. Start the install again."})
		return
	}

	clientID, err := h.opts.Store.Get(ctx, EnvClientID)
	if err != nil {
		h.storeError(w, r, err)
		return
	}
	clientSecret, err := h.opts.Store.Get(ctx, EnvClientSecret)
	if err != nil {
		h.storeError(w, r, err)
		return
	}
	inst, err := h.opts.API.ExchangeCode(ctx, clientID, clientSecret, q.Get("code"), base+PathOAuthCallback)
	if err != nil {
		h.opts.Logger.WarnContext(ctx, "failed to finish slack install", "error", err.Error())
		h.page(w, r, pageState{err: fmt.Sprintf("Slack didn't finish the install: %s", err)})
		return
	}

	st, err := h.status(ctx)
	if err != nil {
		h.storeError(w, r, err)
		return
	}
	if st.TeamID != "" && st.TeamID != inst.TeamID {
		h.opts.Logger.WarnContext(ctx, "refused slack install into another workspace", "team_id", inst.TeamID, "installed_team_id", st.TeamID)
		h.page(w, r, pageState{err: fmt.Sprintf("This app is already installed in %s. It can't be moved to another workspace from here.", st.TeamName)})
		return
	}
	err = h.opts.Store.Save(ctx, map[string]string{
		EnvToken: inst.BotToken,
		EnvTeam:  inst.TeamID + "|" + inst.TeamName,
	})
	if err != nil {
		h.storeError(w, r, err)
		return
	}
	h.opts.Logger.InfoContext(ctx, "slack app installed", "team_id", inst.TeamID, "app_id", inst.AppID, "slack_user", inst.UserID)
	if h.opts.OnInstalled != nil {
		h.opts.OnInstalled(ctx)
	}
	setCookie(w, base, stateCookie, "", -1)
	h.page(w, r, pageState{notice: "Installed. The app can post now.", installer: inst.UserID})
}

// storeError logs a credential store failure and shows a page without its
// details.
func (h *Handler) storeError(w http.ResponseWriter, r *http.Request, err error) {
	h.opts.Logger.ErrorContext(r.Context(), "slack setup failed to read or save credentials", "error", err.Error())
	h.page(w, r, pageState{err: "Couldn't read or save the Slack credentials. The app's logs have the details.", code: http.StatusInternalServerError})
}

// pageState is what a page shows besides the setup's status.
type pageState struct {
	notice string
	err    string
	code   int
	// installer is the Slack user ID of who just installed the app
	installer string
}

type pageView struct {
	AppName      string
	Command      string
	Status       status
	Notice       string
	Error        string
	CSRF         string
	FormAction   string
	ManifestURL  string
	ManifestJSON string
	InstallURL   string
	IconURL      template.URL
	Channels     []channelLink
	Installer    string
}

type channelLink struct {
	ID, URL string
}

func (h *Handler) page(w http.ResponseWriter, r *http.Request, ps pageState) {
	ctx := r.Context()
	base := h.baseURL(r)
	st, err := h.status(ctx)
	if err != nil && ps.err == "" {
		h.storeError(w, r, err)
		return
	}

	csrf := cookieValue(r, base, csrfCookie)
	if csrf == "" {
		csrf = rand.Text()
	}
	manifest := Manifest(h.opts.Name, h.opts.Command, base)
	var pretty bytes.Buffer
	_ = json.Indent(&pretty, manifest, "", "  ")
	formAction := PathSetup
	if u, err := url.Parse(base); err == nil {
		formAction = u.Path + PathSetup
	}

	v := pageView{
		AppName:      h.opts.Name,
		Command:      h.opts.Command,
		Status:       st,
		Notice:       ps.notice,
		Error:        ps.err,
		CSRF:         csrf,
		FormAction:   formAction,
		ManifestURL:  "https://api.slack.com/apps?new_app=1&manifest_json=" + url.QueryEscape(string(manifest)),
		ManifestJSON: pretty.String(),
		InstallURL:   base + PathOAuthInstall,
		Installer:    ps.installer,
	}
	if len(h.opts.Icon) > 0 {
		// the page's own data, so it is safe to mark as a url
		v.IconURL = template.URL("data:image/png;base64," + base64.StdEncoding.EncodeToString(h.opts.Icon))
	}
	if h.opts.Channels != nil {
		for _, ch := range h.opts.Channels() {
			link := channelLink{ID: ch}
			if st.TeamID != "" {
				link.URL = "https://app.slack.com/client/" + url.PathEscape(st.TeamID) + "/" + url.PathEscape(ch)
			}
			v.Channels = append(v.Channels, link)
		}
	}

	var buf bytes.Buffer
	if err := setupTemplate.Execute(&buf, v); err != nil {
		h.opts.Logger.ErrorContext(ctx, "failed to render slack setup page", "error", err.Error())
		http.Error(w, "failed to render the setup page", http.StatusInternalServerError)
		return
	}
	setCookie(w, base, csrfCookie, csrf, 3600)
	header := w.Header()
	header.Set("Content-Type", "text/html; charset=utf-8")
	header.Set("Cache-Control", "no-store")
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Content-Security-Policy", "default-src 'none'; img-src data:; style-src 'unsafe-inline'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
	code := ps.code
	if code == 0 {
		code = http.StatusOK
		if ps.err != "" {
			code = http.StatusBadRequest
		}
	}
	w.WriteHeader(code)
	_, _ = w.Write(buf.Bytes())
}
