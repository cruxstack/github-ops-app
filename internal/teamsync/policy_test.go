package teamsync

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cruxstack/github-ops-app/internal/domain"
	"github.com/cruxstack/github-ops-app/internal/fakes"
)

// fakeChecker fails the name requirement for members named in failing,
// and the key types for those in keys, and errors for those in broken,
// counting the checks of each member.
type fakeChecker struct {
	mu      sync.Mutex
	failing map[string]bool
	keys    map[string]bool
	broken  map[string]bool
	checked map[string]int
	emails  map[string]string
}

func (c *fakeChecker) CheckMember(_ context.Context, login string, profile domain.UserProfile) ([]domain.PolicyViolation, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.checked == nil {
		c.checked, c.emails = map[string]int{}, map[string]string{}
	}
	c.checked[login]++
	c.emails[login] = profile.Email
	if c.broken[login] {
		return nil, errors.New("failed to list ssh keys of github user '" + login + "': boom")
	}
	var violations []domain.PolicyViolation
	if c.failing[login] {
		violations = append(violations, domain.PolicyViolation{Kind: domain.ViolationName, NameProblem: domain.NameMissing})
	}
	if c.keys[login] {
		violations = append(violations, domain.PolicyViolation{Kind: domain.ViolationProhibitedKey, KeyType: "dsa"})
	}
	return violations, nil
}

// withClock makes a Syncer's syncs happen at now.
func withClock(now time.Time) Option {
	return func(s *Syncer) {
		s.now = func() time.Time { return now }
	}
}

// policySync syncs two groups, eng and ops, that share bob, and records the
// members each team was synced with.
func policySync(t *testing.T, checker *fakeChecker, policy domain.MemberPolicy, opts ...Option) (*domain.SyncResult, map[string][]string) {
	t.Helper()
	groups := map[string][]string{"eng": {"alice", "Bob", "carol"}, "ops": {"bob", "dave"}}
	okta := &fakes.Okta{GetGroupInfoFn: func(_ context.Context, name string) (*domain.GroupInfo, error) {
		profiles := map[string]domain.UserProfile{}
		for _, m := range groups[name] {
			profiles[strings.ToLower(m)] = domain.UserProfile{Email: strings.ToLower(m) + "@example.com"}
		}
		return &domain.GroupInfo{Name: name, Members: groups[name], Profiles: profiles}, nil
	}}
	var mu sync.Mutex
	synced := map[string][]string{}
	gh := &fakes.GitHub{SyncTeamMembersFn: func(_ context.Context, slug string, desired []string, _ float64) (*domain.TeamSyncResult, error) {
		mu.Lock()
		defer mu.Unlock()
		synced[slug] = slices.Clone(desired)
		return &domain.TeamSyncResult{TeamName: slug, Members: desired}, nil
	}}
	rules := []domain.SyncRule{{OktaGroupName: "eng"}, {OktaGroupName: "ops"}}
	opts = append([]Option{WithMemberPolicy(checker, policy)}, opts...)
	result, err := NewSyncer(okta, gh, rules, 0.5, discard, opts...).Sync(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return result, synced
}

func TestSync_MemberPolicyEnforced(t *testing.T) {
	checker := &fakeChecker{failing: map[string]bool{"Bob": true, "bob": true}, broken: map[string]bool{"carol": true}}
	policy := domain.MemberPolicy{Name: domain.NamePresent, Enforce: true}
	result, synced := policySync(t, checker, policy)

	if got := strings.Join(synced["eng"], ","); got != "alice,carol" {
		t.Errorf("eng synced with %s, want bob kept out and carol, who couldn't be checked, kept in", got)
	}
	if got := strings.Join(synced["ops"], ","); got != "dave" {
		t.Errorf("ops synced with %s, want bob kept out", got)
	}
	if checker.checked["Bob"]+checker.checked["bob"] != 1 {
		t.Errorf("bob checked %d times, want once across both groups", checker.checked["Bob"]+checker.checked["bob"])
	}
	if checker.emails["alice"] != "alice@example.com" {
		t.Errorf("checker got profile email %q, want the okta profile", checker.emails["alice"])
	}

	if len(result.NonCompliant) != 1 {
		t.Fatalf("non-compliant = %+v, want bob", result.NonCompliant)
	}
	bob := result.NonCompliant[0]
	if bob.Login != "Bob" || bob.Email != "bob@example.com" || strings.Join(bob.Teams, ",") != "eng,ops" || len(bob.Violations) != 1 || !bob.KeptOut {
		t.Errorf("bob = %+v, want him kept out of both teams, his email, and his violation", bob)
	}
	if result.NameFailingSince != nil {
		t.Errorf("a policy without a grace period has a record to save: %v", result.NameFailingSince)
	}
	if len(result.PolicyErrors) != 1 || !strings.Contains(result.PolicyErrors[0], "carol") {
		t.Errorf("policy errors = %v, want carol's", result.PolicyErrors)
	}
	if result.Policy.Name != domain.NamePresent || !result.HasErrors() {
		t.Errorf("result policy = %+v, has errors = %v", result.Policy, result.HasErrors())
	}
	if got := strings.Join(result.Reports[0].MembersNonCompliant, ","); got != "Bob" {
		t.Errorf("eng report non-compliant = %s, want Bob", got)
	}
}

func TestSync_MemberPolicyNameGrace(t *testing.T) {
	day := func(d int) time.Time { return time.Date(2026, 12, d, 0, 0, 0, 0, time.UTC) }
	now := day(10).Add(15 * time.Hour)
	policy := domain.MemberPolicy{Name: domain.NamePresent, Enforce: true, NameGraceDays: 7}
	since := map[string]time.Time{"alice": day(1), "carol": day(2), "erin": day(5)}
	checker := &fakeChecker{
		failing: map[string]bool{"alice": true, "Bob": true, "bob": true},
		keys:    map[string]bool{"dave": true},
	}
	result, synced := policySync(t, checker, policy, WithNameGrace(since), withClock(now))

	if got := strings.Join(synced["eng"], ","); got != "Bob,carol" {
		t.Errorf("eng synced with %s, want alice, whose grace period ended, kept out, and bob, in his, kept in", got)
	}
	if got := strings.Join(synced["ops"], ","); got != "bob" {
		t.Errorf("ops synced with %s, want dave, whose keys get no grace period, kept out", got)
	}
	want := map[string]struct {
		keptOut  bool
		deadline time.Time
	}{
		"alice": {true, day(9)},
		"Bob":   {false, day(18)},
		"dave":  {true, time.Time{}},
	}
	if len(result.NonCompliant) != len(want) {
		t.Fatalf("non-compliant = %+v", result.NonCompliant)
	}
	for _, m := range result.NonCompliant {
		w := want[m.Login]
		if m.KeptOut != w.keptOut || !m.NameDeadline.Equal(w.deadline) {
			t.Errorf("%s: kept out %v, deadline %s; want %v, %s", m.Login, m.KeptOut, m.NameDeadline, w.keptOut, w.deadline)
		}
	}
	// carol complies and erin left every group, so both lose their day
	next := result.NameFailingSince
	if len(next) != 2 || !next["alice"].Equal(day(1)) || !next["bob"].Equal(day(10)) {
		t.Errorf("next name failing since = %v, want alice's day kept and bob's begun today", next)
	}

	// members who weren't checked keep their day when the sync had errors
	checker = &fakeChecker{failing: map[string]bool{"alice": true}, broken: map[string]bool{"carol": true}}
	result, _ = policySync(t, checker, policy, WithNameGrace(since), withClock(now))
	next = result.NameFailingSince
	if len(next) != 3 || !next["carol"].Equal(day(2)) || !next["erin"].Equal(day(5)) {
		t.Errorf("next name failing since = %v, want carol and erin kept after an error", next)
	}
}

func TestSync_MemberPolicyNameGraceUnknown(t *testing.T) {
	policy := domain.MemberPolicy{Name: domain.NamePresent, Enforce: true, NameGraceDays: 7}
	checker := &fakeChecker{failing: map[string]bool{"alice": true}, keys: map[string]bool{"dave": true}}
	result, synced := policySync(t, checker, policy, WithNameGrace(nil))

	if got := strings.Join(synced["eng"], ","); got != "alice,Bob,carol" {
		t.Errorf("eng synced with %s, want alice kept in when her grace period's start is unknown", got)
	}
	if got := strings.Join(synced["ops"], ","); got != "bob" {
		t.Errorf("ops synced with %s, want dave kept out for his keys", got)
	}
	if result.NonCompliant[0].KeptOut || !result.NonCompliant[0].NameDeadline.IsZero() || result.NameFailingSince != nil {
		t.Errorf("alice = %+v, next = %v; want no deadline and nothing to save", result.NonCompliant[0], result.NameFailingSince)
	}
}

func TestSync_MemberPolicyReportOnly(t *testing.T) {
	checker := &fakeChecker{failing: map[string]bool{"Bob": true, "bob": true}}
	result, synced := policySync(t, checker, domain.MemberPolicy{Name: domain.NamePresent})

	if got := strings.Join(synced["eng"], ","); got != "alice,Bob,carol" {
		t.Errorf("eng synced with %s, want everyone when the policy isn't enforced", got)
	}
	if len(result.NonCompliant) != 1 || strings.Join(result.NonCompliant[0].Teams, ",") != "eng,ops" || result.NonCompliant[0].KeptOut {
		t.Errorf("non-compliant = %+v, want bob reported, not kept out, with the teams he'd be kept out of", result.NonCompliant)
	}
}

func TestSync_NoMemberPolicy(t *testing.T) {
	checker := &fakeChecker{failing: map[string]bool{"alice": true}}
	result, synced := policySync(t, checker, domain.MemberPolicy{Enforce: true})
	if len(checker.checked) != 0 || len(synced["eng"]) != 3 || result.Policy.Enabled() || result.NonCompliant != nil {
		t.Errorf("a policy that requires nothing checked %v and synced %v", checker.checked, synced)
	}
}

func TestDetectOrphanedUsers_LeavesOutNonCompliantMembers(t *testing.T) {
	gh := &fakes.GitHub{ListOrgMembersFn: func(context.Context) ([]string, error) {
		return []string{"alice", "bob", "carol"}, nil
	}}
	result := &domain.SyncResult{
		Reports:      []*domain.SyncReport{{GitHubTeam: "eng", TeamResolved: true, Members: []string{"alice"}}},
		NonCompliant: []*domain.NonCompliantMember{{Login: "Bob"}},
	}
	report, err := NewSyncer(&fakes.Okta{}, gh, nil, 0.5, discard).DetectOrphanedUsers(context.Background(), result)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(report.OrphanedUsers, ","); got != "carol" {
		t.Errorf("orphaned = %s, want carol: bob is in the sync report as out of compliance", got)
	}
}
