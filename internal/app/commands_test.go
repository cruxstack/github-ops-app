package app

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cruxstack/github-ops-app/internal/config"
	"github.com/cruxstack/github-ops-app/internal/domain"
	"github.com/cruxstack/github-ops-app/internal/fakes"
	"github.com/cruxstack/github-ops-app/internal/state"
)

const (
	testSigningSecret = "slack-signing-secret"
	allowedUser       = "U0ALLOWED"
	responseURL       = "https://hooks.slack.com/commands/T1/1/abc"
)

func commandConfig() *config.Config {
	cfg := testConfig()
	cfg.SlackApp = config.SlackApp{Name: "GitHub Ops", Command: "/github-ops"}
	cfg.Slack = config.Slack{
		Enabled:             true,
		Token:               "xoxb-1",
		SigningSecret:       testSigningSecret,
		CommandAllowedUsers: []string{allowedUser},
		Channel:             "C0DEFAULT",
		ChannelOktaSync:     "C0OKTA",
	}
	return cfg
}

// commandRequest builds a slash command request signed at ts.
func commandRequest(t *testing.T, user, text, secret string, ts time.Time) *http.Request {
	t.Helper()
	body := url.Values{
		"command":      {"/github-ops"},
		"text":         {text},
		"user_id":      {user},
		"response_url": {responseURL},
	}.Encode()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/slack/commands", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if secret != "" {
		stamp := strconv.FormatInt(ts.Unix(), 10)
		mac := hmac.New(sha256.New, []byte(secret))
		fmt.Fprintf(mac, "v0:%s:%s", stamp, body)
		req.Header.Set("X-Slack-Request-Timestamp", stamp)
		req.Header.Set("X-Slack-Signature", "v0="+hex.EncodeToString(mac.Sum(nil)))
	}
	return req
}

// command sends a signed slash command and returns its reply text.
func (h *harness) command(t *testing.T, user, text string) string {
	t.Helper()
	rec := h.do(t, commandRequest(t, user, text, testSigningSecret, time.Now()))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d (%s)", rec.Code, rec.Body)
	}
	var reply struct {
		ResponseType string `json:"response_type"`
		Text         string `json:"text"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil {
		t.Fatal(err)
	}
	if reply.ResponseType != "ephemeral" {
		t.Errorf("response_type = %q, want ephemeral", reply.ResponseType)
	}
	return reply.Text
}

func TestSlackCommand_Signature(t *testing.T) {
	h := newHarness(t, commandConfig(), true)
	for name, req := range map[string]*http.Request{
		"unsigned":     commandRequest(t, allowedUser, "sync", "", time.Now()),
		"wrong secret": commandRequest(t, allowedUser, "sync", "other-secret", time.Now()),
		"stale":        commandRequest(t, allowedUser, "sync", testSigningSecret, time.Now().Add(-10*time.Minute)),
	} {
		if rec := h.do(t, req); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: status %d, want 401", name, rec.Code)
		}
	}
	if h.okta.Count("GetGroupInfo") != 0 {
		t.Error("a sync ran for an unverified request")
	}

	cfg := commandConfig()
	cfg.Slack.SigningSecret = ""
	h = newHarness(t, cfg, true)
	if rec := h.do(t, commandRequest(t, allowedUser, "sync", testSigningSecret, time.Now())); rec.Code != http.StatusNotFound {
		t.Errorf("commands off: status %d, want 404", rec.Code)
	}
}

func TestSlackCommand_HelpAndUnknown(t *testing.T) {
	cfg := commandConfig()
	cfg.SecurityAlerts.Enabled = false
	h := newHarness(t, cfg, true)

	// anyone may ask for help
	for _, text := range []string{"", "help", "  HELP "} {
		reply := h.command(t, "U0SOMEONE", text)
		if !strings.Contains(reply, "/github-ops sync") || strings.Contains(reply, "security-alerts") {
			t.Errorf("help for %q = %q", text, reply)
		}
	}
	if reply := h.command(t, allowedUser, "<!channel>"); !strings.Contains(reply, "I don't know `&lt;!channel&gt;`") {
		t.Errorf("unknown command reply = %q", reply)
	}
}

func TestSlackCommand_RefusesUsersNotAllowed(t *testing.T) {
	h := newHarness(t, commandConfig(), true)
	reply := h.command(t, "U0SOMEONE", "sync")
	if !strings.Contains(reply, "aren't allowed") || !strings.Contains(reply, "U0SOMEONE") {
		t.Errorf("reply = %q", reply)
	}
	if h.okta.Count("GetGroupInfo") != 0 || h.notifier.Sent() != 0 {
		t.Error("a sync ran for a user who isn't allowed")
	}
}

func TestSlackCommand_DisabledAction(t *testing.T) {
	cfg := commandConfig()
	cfg.SecurityAlerts.Enabled = false
	h := newHarness(t, cfg, true)
	if reply := h.command(t, allowedUser, "security-alerts"); !strings.Contains(reply, "isn't turned on") {
		t.Errorf("reply = %q", reply)
	}
}

func TestSlackCommand_RunsSyncAndReplies(t *testing.T) {
	h := newHarness(t, commandConfig(), true)

	// without a dispatcher or background, the job runs before the response
	reply := h.command(t, allowedUser, "Sync")
	if !strings.Contains(reply, "Started the Okta sync") || !strings.Contains(reply, "<#C0OKTA>") {
		t.Errorf("reply = %q", reply)
	}
	if len(h.notifier.OktaSyncs) != 1 {
		t.Errorf("okta sync reports = %d, want 1", len(h.notifier.OktaSyncs))
	}
	if len(h.notifier.Replies) != 1 || h.notifier.Replies[0].ResponseURL != responseURL ||
		!strings.Contains(h.notifier.LastReply(), "Okta sync finished: 1 team(s)") {
		t.Errorf("replies = %+v", h.notifier.Replies)
	}
}

func TestSlackCommand_Dispatches(t *testing.T) {
	var got []Job
	dispatchErr := error(nil)
	h := &harness{github: &fakes.GitHub{}, okta: &fakes.Okta{}, notifier: &fakes.Notifier{}}
	a, err := New(commandConfig(), slog.New(slog.DiscardHandler),
		WithGitHubClient(h.github), WithOktaClient(h.okta), WithNotifier(h.notifier),
		WithDispatcher(func(_ context.Context, job Job) error {
			got = append(got, job)
			return dispatchErr
		}))
	if err != nil {
		t.Fatal(err)
	}
	h.app = a

	h.command(t, allowedUser, "alerts")
	want := Job{Action: ActionSecurityAlerts, SlackUser: allowedUser, ResponseURL: responseURL}
	if len(got) != 1 || got[0] != want {
		t.Errorf("dispatched = %+v, want %+v", got, want)
	}
	if h.github.Count("ListSecurityAlerts") != 0 {
		t.Error("the job ran in the request")
	}

	dispatchErr = errors.New("invoke failed")
	if reply := h.command(t, allowedUser, "sync"); !strings.Contains(reply, "Couldn't start the Okta sync") {
		t.Errorf("reply = %q", reply)
	}
}

func TestRunJob_SecurityAlerts(t *testing.T) {
	h := newHarness(t, commandConfig(), true)
	ctx := context.Background()
	if err := h.app.RunJob(ctx, Job{Action: ActionSecurityAlerts, ResponseURL: responseURL}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.notifier.LastReply(), "No open alerts older than 30 days") {
		t.Errorf("reply = %q", h.notifier.LastReply())
	}

	h.github.ListSecurityAlertsFn = func(context.Context, domain.SecurityAlertsQuery) (*domain.SecurityAlertsReport, error) {
		return nil, errors.New("github down")
	}
	if err := h.app.RunJob(ctx, Job{Action: ActionSecurityAlerts, ResponseURL: responseURL}); err == nil {
		t.Error("failed report returned no error")
	}
	if reply := h.notifier.LastReply(); !strings.Contains(reply, "failed") || strings.Contains(reply, "github down") {
		t.Errorf("failure reply = %q, want no error details", reply)
	}

	if err := h.app.RunJob(ctx, Job{Action: "nope"}); !errors.Is(err, domain.ErrUnknownAction) {
		t.Errorf("unknown action: error = %v", err)
	}
}

func TestRunJob_QueuedSyncIsPostedWhenItRuns(t *testing.T) {
	cfg := commandConfig()
	cfg.Okta.OrphanedUserNotifications = false
	cfg.Reports = config.Reports{Repeat: config.ReportRepeatDaily, DailyTime: config.TimeOfDay{Hour: 9}, Location: time.UTC}
	h, _ := newDailyHarness(t, cfg, state.NewMemory())

	// a scheduled sync posts once and then blocks while the job is queued
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	var once sync.Once
	h.okta.GetGroupInfoFn = func(_ context.Context, name string) (*domain.GroupInfo, error) {
		once.Do(func() {
			started <- struct{}{}
			<-release
		})
		return &domain.GroupInfo{Name: name}, nil
	}

	var wg sync.WaitGroup
	wg.Go(func() {
		if err := h.app.RunScheduled(context.Background(), ActionOktaSync); err != nil {
			t.Errorf("scheduled sync: %v", err)
		}
	})
	<-started
	if err := h.app.RunJob(context.Background(), Job{Action: ActionOktaSync, ResponseURL: responseURL}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.notifier.LastReply(), "already running") {
		t.Errorf("reply = %q", h.notifier.LastReply())
	}
	close(release)
	wg.Wait()

	// the follow-up changed nothing, but someone asked for it
	if got := len(h.notifier.OktaSyncs); got != 2 {
		t.Errorf("okta sync reports = %d, want 2", got)
	}
}
