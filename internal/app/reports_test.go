package app

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/cruxstack/github-ops-app/internal/config"
	"github.com/cruxstack/github-ops-app/internal/domain"
	"github.com/cruxstack/github-ops-app/internal/fakes"
	"github.com/cruxstack/github-ops-app/internal/state"
)

// clock is a settable test clock.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

func dailyConfig() *config.Config {
	cfg := testConfig()
	cfg.Okta.OrphanedUserNotifications = false
	cfg.Reports = config.Reports{Repeat: config.ReportRepeatDaily, DailyTime: config.TimeOfDay{Hour: 9}, Location: time.UTC}
	return cfg
}

func newDailyHarness(t *testing.T, cfg *config.Config, store domain.StateStore) (*harness, *clock) {
	t.Helper()
	h := &harness{github: &fakes.GitHub{}, okta: &fakes.Okta{}, notifier: &fakes.Notifier{}}
	c := &clock{}
	a, err := New(cfg, slog.New(slog.DiscardHandler),
		WithGitHubClient(h.github), WithOktaClient(h.okta), WithNotifier(h.notifier),
		WithStateStore(store), WithClock(c.Now))
	if err != nil {
		t.Fatal(err)
	}
	h.app = a
	// by default a sync changes nothing
	h.github.SyncTeamMembersFn = func(_ context.Context, slug string, desired []string, _ float64) (*domain.TeamSyncResult, error) {
		return &domain.TeamSyncResult{TeamName: slug, Members: desired}, nil
	}
	return h, c
}

func at(day, hour, minute int) time.Time {
	return time.Date(2026, time.March, day, hour, minute, 0, 0, time.UTC)
}

func TestReports_EveryRunPostsEveryRun(t *testing.T) {
	h := newHarness(t, testConfig(), true)
	for range 3 {
		if err := h.app.RunScheduled(context.Background(), ActionOktaSync); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(h.notifier.OktaSyncs); got != 3 {
		t.Errorf("posts = %d, want 3", got)
	}
}

func TestReports_DailyPostsChangesAndOnceADay(t *testing.T) {
	h, c := newDailyHarness(t, dailyConfig(), state.NewMemory())
	ctx := context.Background()

	steps := []struct {
		name  string
		now   time.Time
		setup func()
		want  int // posts so far
	}{
		{"first run posts", at(10, 8, 0), nil, 1},
		{"unchanged before the day's time", at(10, 8, 30), nil, 1},
		{"due at the day's time", at(10, 9, 5), nil, 2},
		{"unchanged after", at(10, 10, 0), nil, 2},
		{"members added", at(10, 11, 0), func() {
			h.github.SyncTeamMembersFn = func(_ context.Context, slug string, desired []string, _ float64) (*domain.TeamSyncResult, error) {
				return &domain.TeamSyncResult{TeamName: slug, MembersAdded: []string{"new"}, Members: desired}, nil
			}
		}, 3},
		{"no change after members added", at(10, 12, 0), func() {
			h.github.SyncTeamMembersFn = func(_ context.Context, slug string, desired []string, _ float64) (*domain.TeamSyncResult, error) {
				return &domain.TeamSyncResult{TeamName: slug, Members: desired}, nil
			}
		}, 3},
		{"a group starts failing", at(10, 13, 0), func() {
			h.okta.GetGroupInfoFn = func(context.Context, string) (*domain.GroupInfo, error) { return nil, errors.New("okta down") }
		}, 4},
		{"still failing", at(10, 14, 0), nil, 4},
		{"next day", at(11, 9, 0), nil, 5},
	}
	for _, step := range steps {
		if step.setup != nil {
			step.setup()
		}
		c.Set(step.now)
		_ = h.app.RunScheduled(ctx, ActionOktaSync)
		if got := len(h.notifier.OktaSyncs); got != step.want {
			t.Fatalf("%s: posts = %d, want %d", step.name, got, step.want)
		}
	}

	// someone asking for a sync always gets its report
	if err := h.app.RunJob(ctx, Job{Action: ActionOktaSync}); err == nil {
		t.Error("failing sync returned no error")
	}
	if got := len(h.notifier.OktaSyncs); got != 6 {
		t.Errorf("requested sync: posts = %d, want 6", got)
	}
}

func TestReports_DailyEmptyReportIsRemembered(t *testing.T) {
	h, c := newDailyHarness(t, dailyConfig(), state.NewMemory())
	ctx := context.Background()

	open := &domain.SecurityAlertsReport{TotalAlerts: 1, AlertsByRepo: map[string][]domain.SecurityAlert{
		"acme/web": {{Type: "dependabot", Number: 1, Severity: "high"}},
	}}
	none := &domain.SecurityAlertsReport{AlertsByRepo: map[string][]domain.SecurityAlert{}}
	var current *domain.SecurityAlertsReport
	h.github.ListSecurityAlertsFn = func(context.Context, domain.SecurityAlertsQuery) (*domain.SecurityAlertsReport, error) {
		return current, nil
	}

	for i, step := range []struct {
		alerts *domain.SecurityAlertsReport
		want   int
	}{
		{open, 1},
		{open, 1}, // unchanged
		{none, 1}, // nothing to post, but remembered
		{open, 2}, // back, so it's news again
	} {
		current = step.alerts
		c.Set(at(10, 10+i, 0))
		if err := h.app.RunScheduled(ctx, ActionSecurityAlerts); err != nil {
			t.Fatal(err)
		}
		if got := len(h.notifier.SecurityAlerts); got != step.want {
			t.Fatalf("step %d: posts = %d, want %d", i, got, step.want)
		}
	}
}

func TestReports_EveryRunSkipsEmptyReports(t *testing.T) {
	h := newHarness(t, testConfig(), true)
	if err := h.app.RunScheduled(context.Background(), ActionSecurityAlerts); err != nil {
		t.Fatal(err)
	}
	if got := len(h.notifier.SecurityAlerts); got != 0 {
		t.Errorf("empty report posted %d times", got)
	}
}

// brokenStore fails every read and write.
type brokenStore struct{}

func (brokenStore) Get(context.Context, string) ([]byte, error) { return nil, errors.New("denied") }
func (brokenStore) Put(context.Context, string, []byte) error   { return errors.New("denied") }

func TestReports_StateFailurePostsAnyway(t *testing.T) {
	h, c := newDailyHarness(t, dailyConfig(), brokenStore{})
	for i := range 2 {
		c.Set(at(10, 10+i, 0))
		if err := h.app.RunScheduled(context.Background(), ActionOktaSync); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(h.notifier.OktaSyncs); got != 2 {
		t.Errorf("posts = %d, want 2", got)
	}
}

func TestReports_ReportsDue(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	cfg := dailyConfig()
	cfg.Reports.Location = ny
	cfg.Reports.DailyTime = config.TimeOfDay{Hour: 9, Minute: 30}
	a, err := New(cfg, slog.New(slog.DiscardHandler), WithGitHubClient(&fakes.GitHub{}), WithOktaClient(&fakes.Okta{}), WithStateStore(state.NewMemory()))
	if err != nil {
		t.Fatal(err)
	}

	// daylight saving time starts on 2026-03-08 in new york
	for now, want := range map[time.Time]time.Time{
		at(8, 14, 0):   time.Date(2026, time.March, 8, 9, 30, 0, 0, ny),
		at(8, 13, 0):   time.Date(2026, time.March, 7, 9, 30, 0, 0, ny),
		at(10, 3, 0):   time.Date(2026, time.March, 9, 9, 30, 0, 0, ny),
		at(10, 13, 30): time.Date(2026, time.March, 10, 9, 30, 0, 0, ny),
	} {
		if got := a.reportsDue(now); !got.Equal(want) {
			t.Errorf("reportsDue(%v) = %v, want %v", now, got, want.UTC())
		}
	}
}

func TestReports_Fingerprints(t *testing.T) {
	alerts := func(age int, order ...string) *domain.SecurityAlertsReport {
		r := &domain.SecurityAlertsReport{AlertsByRepo: map[string][]domain.SecurityAlert{}}
		for i, repo := range order {
			r.AlertsByRepo[repo] = append(r.AlertsByRepo[repo], domain.SecurityAlert{Type: "dependabot", Number: i % 2, Severity: "high", AgeDays: age})
		}
		return r
	}
	if securityAlertsFingerprint(alerts(30, "a", "b")) != securityAlertsFingerprint(alerts(31, "a", "b")) {
		t.Error("alert age changed the fingerprint")
	}
	if securityAlertsFingerprint(alerts(30, "a", "b")) == securityAlertsFingerprint(alerts(30, "a", "c")) {
		t.Error("different alerts have the same fingerprint")
	}

	sync := func(errText string, skipped ...string) *domain.SyncResult {
		return &domain.SyncResult{Reports: []*domain.SyncReport{{Rule: "r", OktaGroup: "g", GitHubTeam: "t", Errors: []string{errText}, MembersSkippedExternal: skipped}}}
	}
	if oktaSyncFingerprint(sync("timeout")) != oktaSyncFingerprint(sync("502 bad gateway")) {
		t.Error("error text changed the fingerprint")
	}
	if oktaSyncFingerprint(sync("x")) == oktaSyncFingerprint(sync("x", "bob")) {
		t.Error("a skipped member didn't change the fingerprint")
	}
	failing := func(violations ...domain.PolicyViolation) *domain.SyncResult {
		r := sync("x")
		r.NonCompliant = []*domain.NonCompliantMember{{Login: "Bob", Violations: violations}}
		return r
	}
	noName := domain.PolicyViolation{Kind: domain.ViolationName, NameProblem: domain.NameMissing}
	key := domain.PolicyViolation{Kind: domain.ViolationProhibitedKey, KeyKind: domain.KeyKindAuthentication, KeyFingerprint: "SHA256:a"}
	if oktaSyncFingerprint(sync("x")) == oktaSyncFingerprint(failing(noName)) {
		t.Error("a member who fails the policy didn't change the fingerprint")
	}
	if oktaSyncFingerprint(failing(noName)) == oktaSyncFingerprint(failing(noName, key)) {
		t.Error("a new violation didn't change the fingerprint")
	}
	withErrors := sync("x")
	withErrors.PolicyErrors = []string{"timeout"}
	if oktaSyncFingerprint(sync("x")) == oktaSyncFingerprint(withErrors) {
		t.Error("members who could not be checked didn't change the fingerprint")
	}

	if orphanedUsersFingerprint([]string{"Bob", "alice"}) != orphanedUsersFingerprint([]string{"alice", "bob"}) {
		t.Error("orphaned users fingerprint depends on order or case")
	}
}
