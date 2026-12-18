package okta

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cruxstack/github-ops-app/internal/domain"
)

func testKeyPEM(t *testing.T, pkcs8 bool) []byte {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	if !pkcs8 {
		return pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
}

func TestToPKCS1(t *testing.T) {
	pkcs1 := testKeyPEM(t, false)
	pkcs8 := testKeyPEM(t, true)
	escaped := []byte(strings.ReplaceAll(string(pkcs8), "\n", `\n`))

	for name, in := range map[string][]byte{"pkcs1": pkcs1, "pkcs8": pkcs8, "escaped": escaped} {
		out, err := toPKCS1(in)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		block, _ := pem.Decode(out)
		if block == nil || block.Type != "RSA PRIVATE KEY" {
			t.Fatalf("%s: output is not a pkcs1 pem block", name)
		}
	}

	for name, in := range map[string][]byte{
		"empty":   nil,
		"garbage": []byte("nope"),
		"cert":    pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte{1}}),
	} {
		if _, err := toPKCS1(in); err == nil {
			t.Errorf("%s: toPKCS1 succeeded, want error", name)
		}
	}
}

func TestNormalizeUsername(t *testing.T) {
	tests := []struct{ in, want string }{
		{"octocat", "octocat"},
		{"\t@octocat\n", "octocat"},
		{"", ""},
	}
	for _, tt := range tests {
		if got := normalizeUsername(tt.in); got != tt.want {
			t.Errorf("normalizeUsername(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

// fakeOkta serves the token endpoint, two pages of groups, and group members.
func fakeOkta(t *testing.T, members map[string][]map[string]any) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	writeJSON := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	group := func(id, name string) map[string]any {
		return map[string]any{"id": id, "type": "OKTA_GROUP", "objectClass": []string{"okta:user_group"}, "profile": map[string]any{"name": name}}
	}

	mux.HandleFunc("POST /oauth2/v1/token", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"token_type": "Bearer", "expires_in": 3600, "access_token": "okta-token", "scope": "okta.groups.read okta.users.read"})
	})
	mux.HandleFunc("GET /api/v1/groups", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer okta-token" {
			t.Errorf("groups request authorization = %q", r.Header.Get("Authorization"))
		}
		if q := r.URL.Query().Get("q"); q != "" {
			writeJSON(w, []any{group("g-eng", "eng-platform"), group("g-eng2", q)})
			return
		}
		if r.URL.Query().Get("after") == "" {
			w.Header().Set("Link", fmt.Sprintf(`<https://%s/api/v1/groups?after=g2&limit=200>; rel="next"`, r.Host))
			writeJSON(w, []any{group("g-eng", "eng-platform"), group("g-sales", "sales")})
			return
		}
		writeJSON(w, []any{group("g-broken", "eng-broken"), group("g-data", "eng-data")})
	})
	mux.HandleFunc("GET /api/v1/groups/{id}/users", func(w http.ResponseWriter, r *http.Request) {
		users, ok := members[r.PathValue("id")]
		if !ok {
			w.WriteHeader(http.StatusInternalServerError)
			writeJSON(w, map[string]any{"errorCode": "E0000009", "errorSummary": "internal error"})
			return
		}
		writeJSON(w, users)
	})

	srv := httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func user(status, email string, profile map[string]any) map[string]any {
	p := map[string]any{"email": email, "login": email}
	for k, v := range profile {
		p[k] = v
	}
	return map[string]any{"id": "u-" + email, "status": status, "profile": p}
}

func newTestClient(t *testing.T, srv *httptest.Server, field string) *Client {
	t.Helper()
	c, err := New(Options{
		Domain:          "example.okta.com",
		ClientID:        "client",
		PrivateKey:      testKeyPEM(t, true),
		GitHubUserField: field,
		BaseURL:         srv.URL,
		HTTPClient:      srv.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestGetGroupsByPattern(t *testing.T) {
	srv := fakeOkta(t, map[string][]map[string]any{
		"g-eng": {
			user("ACTIVE", "a@x.com", map[string]any{"githubUsername": "Alice", "firstName": "Alice", "lastName": " Núñez ", "nickName": "Al"}),
			user("PASSWORD_EXPIRED", "b@x.com", map[string]any{"githubUsername": " @bob "}),
			user("LOCKED_OUT", "c@x.com", map[string]any{"githubUsername": "carol"}),
			user("SUSPENDED", "d@x.com", map[string]any{"githubUsername": "dave"}),
			user("DEPROVISIONED", "e@x.com", map[string]any{"githubUsername": "erin"}),
			user("STAGED", "f@x.com", map[string]any{"githubUsername": "frank"}),
			user("ACTIVE", "g@x.com", nil),
			user("ACTIVE", "h@x.com", map[string]any{"githubUsername": "../../admin"}),
		},
		"g-data": {user("ACTIVE", "i@x.com", map[string]any{"githubUsername": "ivan"})},
	})
	c := newTestClient(t, srv, "githubUsername")

	groups, err := c.GetGroupsByPattern(context.Background(), "^eng-")
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 3 {
		t.Fatalf("matched %d groups, want 3 across both pages", len(groups))
	}

	byName := map[string]int{}
	for i, g := range groups {
		byName[g.Name] = i
	}
	eng := groups[byName["eng-platform"]]
	if got := strings.Join(eng.Members, ","); got != "Alice,bob,carol" {
		t.Errorf("members = %s, want Alice,bob,carol", got)
	}
	want := domain.UserProfile{Email: "a@x.com", FirstName: "Alice", LastName: "Núñez", NickName: "Al"}
	if got := eng.Profile("alice"); got != want {
		t.Errorf("alice's profile = %+v, want %+v", got, want)
	}
	if got := eng.Profile("bob"); got.Email != "b@x.com" {
		t.Errorf("bob's profile = %+v, want his email", got)
	}
	if len(eng.SkippedNoGitHubUsername) != 2 || !slices.Contains(eng.SkippedNoGitHubUsername, "g@x.com") ||
		!strings.Contains(eng.SkippedNoGitHubUsername[1], "invalid github username") {
		t.Errorf("skipped = %v, want the user without a username and the invalid one", eng.SkippedNoGitHubUsername)
	}
	if groups[byName["eng-broken"]].Err == nil {
		t.Error("group whose members failed to load has no error")
	}
	if groups[byName["eng-data"]].Err != nil {
		t.Errorf("eng-data error = %v", groups[byName["eng-data"]].Err)
	}
}

func TestGetGroupInfo_StandardProfileField(t *testing.T) {
	srv := fakeOkta(t, map[string][]map[string]any{
		"g-eng2": {user("ACTIVE", "a@x.com", map[string]any{"nickName": "alice"})},
	})
	c := newTestClient(t, srv, "nickName")

	group, err := c.GetGroupInfo(context.Background(), "Engineering")
	if err != nil {
		t.Fatal(err)
	}
	if group.ID != "g-eng2" || strings.Join(group.Members, ",") != "alice" {
		t.Errorf("group = %+v, want g-eng2 with alice", group)
	}
}

type tokenReply struct {
	status int
	header map[string]string
	body   string
}

// fakeTokenOkta answers token requests with replies, in order, then grants
// a token, and serves an empty group named Engineering. It returns the
// client assertion of each token request so far.
func fakeTokenOkta(t *testing.T, replies ...tokenReply) (*httptest.Server, func() []string) {
	t.Helper()
	var (
		mu         sync.Mutex
		assertions []string
	)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /oauth2/v1/token", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		assertions = append(assertions, r.FormValue("client_assertion"))
		n := len(assertions)
		mu.Unlock()

		reply := tokenReply{status: http.StatusOK, body: `{"token_type":"Bearer","expires_in":3600,"access_token":"okta-token"}`}
		if n <= len(replies) {
			reply = replies[n-1]
		}
		w.Header().Set("Content-Type", "application/json")
		for k, v := range reply.header {
			w.Header().Set(k, v)
		}
		w.WriteHeader(reply.status)
		_, _ = w.Write([]byte(reply.body))
	})
	mux.HandleFunc("GET /api/v1/groups", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"id":"g-eng","type":"OKTA_GROUP","profile":{"name":"Engineering"}}]`))
	})
	mux.HandleFunc("GET /api/v1/groups/{id}/users", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	})

	srv := httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(assertions)
	}
}

// recordSleeps makes c's retries return at once, and returns the waits
// they asked for.
func recordSleeps(c *Client) *[]time.Duration {
	var slept []time.Duration
	c.sleep = func(_ context.Context, d time.Duration) error {
		slept = append(slept, d)
		return nil
	}
	return &slept
}

func TestTokenRefused_ReportsOktaReason(t *testing.T) {
	srv, assertions := fakeTokenOkta(t, tokenReply{
		status: http.StatusBadRequest,
		body:   `{"error":"invalid_client","error_description":"The client_assertion signature is invalid."}`,
	})
	c := newTestClient(t, srv, "githubUsername")
	slept := recordSleeps(c)

	_, err := c.GetGroupInfo(context.Background(), "Engineering")
	if _, ok := errors.AsType[*tokenError](err); !ok {
		t.Fatalf("err = %v, want a token error", err)
	}
	want := "failed to get okta access token: status 400 invalid_client: The client_assertion signature is invalid."
	if !strings.Contains(err.Error(), want) {
		t.Errorf("err = %q, want it to contain %q", err, want)
	}
	if n := len(assertions()); n != 1 || len(*slept) != 0 {
		t.Errorf("token requests = %d, waits = %v; want 1 request and no retry", n, *slept)
	}
}

func TestTokenRateLimited_RetriedAfterReset(t *testing.T) {
	now := time.Now().UTC()
	srv, assertions := fakeTokenOkta(t, tokenReply{
		status: http.StatusTooManyRequests,
		header: map[string]string{
			"Date":               now.Format(http.TimeFormat),
			"X-Rate-Limit-Reset": fmt.Sprint(now.Unix() + 5),
		},
		body: `{"errorCode":"E0000047","errorSummary":"API call exceeded rate limit due to too many requests."}`,
	})
	c := newTestClient(t, srv, "githubUsername")
	slept := recordSleeps(c)

	group, err := c.GetGroupInfo(context.Background(), "Engineering")
	if err != nil {
		t.Fatal(err)
	}
	if group.ID != "g-eng" {
		t.Errorf("group = %+v, want g-eng", group)
	}
	if want := []time.Duration{6 * time.Second}; !slices.Equal(*slept, want) {
		t.Errorf("waits = %v, want %v, until the reset", *slept, want)
	}
	got := assertions()
	if len(got) != 2 || got[0] == got[1] {
		t.Errorf("token requests = %d, want 2 with different client assertions", len(got))
	}
}

func TestTokenUnavailable_StopsRetryingUntilGranted(t *testing.T) {
	unavailable := tokenReply{status: http.StatusServiceUnavailable, header: map[string]string{"Content-Type": "text/html"}, body: "<html>Service Unavailable</html>"}
	replies := slices.Repeat([]tokenReply{unavailable}, rateLimitMaxRetries+2)
	srv, assertions := fakeTokenOkta(t, replies...)
	c := newTestClient(t, srv, "githubUsername")
	slept := recordSleeps(c)

	_, err := c.GetGroupInfo(context.Background(), "Engineering")
	if err == nil || !strings.Contains(err.Error(), "failed to get okta access token: status 503") {
		t.Fatalf("err = %v, want the 503", err)
	}
	if want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}; !slices.Equal(*slept, want) {
		t.Errorf("waits = %v, want %v", *slept, want)
	}
	if n := len(assertions()); n != rateLimitMaxRetries+1 {
		t.Errorf("token requests = %d, want %d", n, rateLimitMaxRetries+1)
	}

	// while it keeps failing, a call is tried once
	if _, err := c.GetGroupsByPattern(context.Background(), "^Eng"); err == nil {
		t.Fatal("second call succeeded, want the 503")
	}
	if n := len(assertions()); n != rateLimitMaxRetries+2 || len(*slept) != 3 {
		t.Errorf("token requests = %d, waits = %v; want one more request and no wait", n, *slept)
	}

	if _, err := c.GetGroupInfo(context.Background(), "Engineering"); err != nil {
		t.Fatal(err)
	}
	if c.tokenFailing.Load() {
		t.Error("retries still off after a token was granted")
	}
}

func TestTokenDPoPChallenge_PassedToSDK(t *testing.T) {
	srv, assertions := fakeTokenOkta(t, tokenReply{
		status: http.StatusBadRequest,
		body:   `{"error":"invalid_dpop_proof","error_description":"The DPoP proof JWT header is missing."}`,
	})
	c := newTestClient(t, srv, "githubUsername")

	if _, err := c.GetGroupInfo(context.Background(), "Engineering"); err != nil {
		t.Fatal(err)
	}
	if n := len(assertions()); n != 2 {
		t.Errorf("token requests = %d, want the challenge and the sdk's dpop request", n)
	}
}
