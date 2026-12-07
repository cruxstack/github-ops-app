package app

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cruxstack/github-ops-app/internal/config"
	"github.com/cruxstack/github-ops-app/internal/domain"
	"github.com/cruxstack/github-ops-app/internal/fakes"
	"github.com/cruxstack/github-ops-app/internal/state"
)

// ed25519Key returns an ed25519 public key in authorized_keys form; seed
// makes keys differ.
func ed25519Key(seed byte) string {
	var blob []byte
	for _, field := range [][]byte{[]byte("ssh-ed25519"), slices.Repeat([]byte{seed}, 32)} {
		blob = binary.BigEndian.AppendUint32(blob, uint32(len(field)))
		blob = append(blob, field...)
	}
	return "ssh-ed25519 " + base64.StdEncoding.EncodeToString(blob)
}

// policyHarness syncs one group, eng, with alice and bob, under a policy
// that prohibits ed25519 keys. keys sets each member's keys.
type policyHarness struct {
	*harness
	mu      sync.Mutex
	keys    map[string][]string
	keyErr  map[string]error
	desired [][]string
}

func newPolicyHarness(t *testing.T, store domain.StateStore, notify bool) *policyHarness {
	t.Helper()
	cfg := testConfig()
	cfg.Okta.OrphanedUserNotifications = false
	cfg.MemberPolicy = config.MemberPolicy{
		MemberPolicy: domain.MemberPolicy{
			ProhibitedKeys: []domain.KeyRule{{Type: domain.KeyTypeEd25519}},
			Enforce:        true,
		},
		NotifyMembers: notify,
	}
	p := &policyHarness{
		harness: &harness{github: &fakes.GitHub{}, okta: &fakes.Okta{}, notifier: &fakes.Notifier{}},
		keys:    map[string][]string{},
		keyErr:  map[string]error{},
	}
	a, err := New(cfg, slog.New(slog.DiscardHandler),
		WithGitHubClient(p.github), WithOktaClient(p.okta), WithNotifier(p.notifier), WithStateStore(store))
	if err != nil {
		t.Fatal(err)
	}
	p.app = a

	p.okta.GetGroupInfoFn = func(_ context.Context, name string) (*domain.GroupInfo, error) {
		return &domain.GroupInfo{Name: name, Members: []string{"alice", "Bob"}, Profiles: map[string]domain.UserProfile{
			"alice": {Email: "alice@example.com"},
			"bob":   {Email: "bob@example.com"},
		}}, nil
	}
	p.github.ListUserSSHKeysFn = func(_ context.Context, login string) ([]domain.SSHKey, error) {
		p.mu.Lock()
		defer p.mu.Unlock()
		if err := p.keyErr[login]; err != nil {
			return nil, err
		}
		var keys []domain.SSHKey
		for _, k := range p.keys[login] {
			keys = append(keys, domain.SSHKey{Kind: domain.KeyKindAuthentication, Key: k})
		}
		return keys, nil
	}
	p.github.SyncTeamMembersFn = func(_ context.Context, slug string, desired []string, _ float64) (*domain.TeamSyncResult, error) {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.desired = append(p.desired, slices.Clone(desired))
		return &domain.TeamSyncResult{TeamName: slug, Members: desired}, nil
	}
	return p
}

func (p *policyHarness) setKeys(login string, keys ...string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.keys[login] = keys
}

func (p *policyHarness) sync(t *testing.T) {
	t.Helper()
	if err := p.app.RunScheduled(context.Background(), ActionOktaSync); err != nil {
		t.Fatal(err)
	}
}

func (p *policyHarness) lastDesired() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.desired[len(p.desired)-1]
}

func TestMemberPolicy_EnforcesAndNotifiesOncePerChange(t *testing.T) {
	p := newPolicyHarness(t, state.NewMemory(), true)
	p.setKeys("Bob", ed25519Key(1))

	p.sync(t)
	if got := strings.Join(p.lastDesired(), ","); got != "alice" {
		t.Errorf("synced members = %s, want only alice", got)
	}
	if got := p.notifier.MemberLogins(); strings.Join(got, ",") != "Bob" {
		t.Fatalf("notified = %v, want Bob", got)
	}
	notice := p.notifier.MemberNotices[0]
	if !notice.Member.KeptOut || notice.GitHubOrg != "acme" || notice.SuggestedKeyType != "rsa-4096" || notice.SecurityKeyType != domain.KeyTypeECDSASK ||
		notice.Member.Email != "bob@example.com" || strings.Join(notice.Member.Teams, ",") != "eng" {
		t.Errorf("notice = %+v, member %+v", notice, notice.Member)
	}
	result := p.notifier.OktaSyncs[0]
	if len(result.NonCompliant) != 1 || !result.IsNonCompliant("bob") || !result.Policy.Enabled() {
		t.Errorf("sync result = %+v, want bob out of compliance", result)
	}

	p.sync(t)
	if n := len(p.notifier.MemberNotices); n != 1 {
		t.Errorf("notices after an unchanged run = %d, want 1", n)
	}

	p.setKeys("Bob", ed25519Key(1), ed25519Key(2))
	p.sync(t)
	if n := len(p.notifier.MemberNotices); n != 2 {
		t.Errorf("notices after a new problem = %d, want 2", n)
	}

	p.setKeys("Bob")
	p.sync(t)
	if got := strings.Join(p.lastDesired(), ","); got != "alice,Bob" {
		t.Errorf("synced members once bob complies = %s, want both", got)
	}
	p.setKeys("Bob", ed25519Key(1))
	p.sync(t)
	if n := len(p.notifier.MemberNotices); n != 3 {
		t.Errorf("notices after bob complied and failed again = %d, want 3", n)
	}
}

func TestMemberPolicy_MemberNotInSlackIsTriedAgain(t *testing.T) {
	p := newPolicyHarness(t, state.NewMemory(), true)
	p.setKeys("Bob", ed25519Key(1))
	p.notifier.MemberErr = domain.ErrRecipientNotFound

	p.sync(t)
	p.sync(t)
	if n := p.notifier.Count("NotifyMember"); n != 2 {
		t.Errorf("notice attempts = %d, want one per run until one is sent", n)
	}
	p.notifier.MemberErr = nil
	p.sync(t)
	p.sync(t)
	if n := len(p.notifier.MemberNotices); n != 1 {
		t.Errorf("notices = %d, want 1", n)
	}
}

func TestMemberPolicy_UncheckedMembersKeepTheirNotices(t *testing.T) {
	p := newPolicyHarness(t, state.NewMemory(), true)
	p.setKeys("Bob", ed25519Key(1))
	p.sync(t)

	p.mu.Lock()
	p.keyErr["Bob"] = errors.New("github is down")
	p.mu.Unlock()
	p.sync(t)
	if got := strings.Join(p.lastDesired(), ","); got != "alice,Bob" {
		t.Errorf("synced members while bob can't be checked = %s, want both, since removing him would use incomplete data", got)
	}
	if errs := p.notifier.OktaSyncs[1].PolicyErrors; len(errs) != 1 || !strings.Contains(errs[0], "github is down") {
		t.Errorf("policy errors = %v", errs)
	}

	p.mu.Lock()
	delete(p.keyErr, "Bob")
	p.mu.Unlock()
	p.sync(t)
	if n := len(p.notifier.MemberNotices); n != 1 {
		t.Errorf("notices = %d, want 1: bob was told before github failed", n)
	}
}

// failingStore fails every read.
type failingStore struct{}

func (*failingStore) Get(context.Context, string) ([]byte, error) {
	return nil, errors.New("ssm unavailable")
}

func (*failingStore) Put(context.Context, string, []byte) error { return nil }

func TestMemberPolicy_NoNoticesWithoutState(t *testing.T) {
	p := newPolicyHarness(t, &failingStore{}, true)
	p.setKeys("Bob", ed25519Key(1))
	p.sync(t)
	if n := p.notifier.Count("NotifyMember"); n != 0 {
		t.Errorf("notices = %d, want none while the record of sent notices can't be read", n)
	}
	if got := strings.Join(p.lastDesired(), ","); got != "alice" {
		t.Errorf("synced members = %s, want the policy enforced anyway", got)
	}
}

func TestMemberPolicy_NotificationsOff(t *testing.T) {
	p := newPolicyHarness(t, state.NewMemory(), false)
	p.setKeys("Bob", ed25519Key(1))
	p.sync(t)
	if n := p.notifier.Count("NotifyMember"); n != 0 {
		t.Errorf("notices = %d, want none", n)
	}
	if len(p.notifier.OktaSyncs) != 1 || len(p.notifier.OktaSyncs[0].NonCompliant) != 1 {
		t.Error("the sync report doesn't list the member who fails the policy")
	}
}

func TestMemberPolicy_ReportOnly(t *testing.T) {
	p := newPolicyHarness(t, state.NewMemory(), true)
	p.app.cfg.MemberPolicy.Enforce = false
	p.setKeys("Bob", ed25519Key(1))
	p.sync(t)
	if got := strings.Join(p.lastDesired(), ","); got != "alice,Bob" {
		t.Errorf("synced members = %s, want both when the policy isn't enforced", got)
	}
	if len(p.notifier.MemberNotices) != 1 || p.notifier.MemberNotices[0].Member.KeptOut {
		t.Errorf("notices = %+v, want one that says bob keeps his teams", p.notifier.MemberNotices)
	}
}

// withNameGrace requires a last name, which bob's profile name lacks, with
// a grace period of a week.
func (p *policyHarness) withNameGrace() {
	p.app.cfg.MemberPolicy.Name = domain.NamePresent
	p.app.cfg.MemberPolicy.NameGraceDays = 7
	p.github.GetUserNameFn = func(_ context.Context, login string) (string, error) {
		if strings.EqualFold(login, "bob") {
			return "bob", nil
		}
		return "Alice Smith", nil
	}
}

func TestMemberPolicy_NameGrace(t *testing.T) {
	store := state.NewMemory()
	p := newPolicyHarness(t, store, true)
	p.withNameGrace()
	ctx := context.Background()

	p.sync(t)
	if got := strings.Join(p.lastDesired(), ","); got != "alice,Bob" {
		t.Errorf("synced members = %s, want bob kept in during his grace period", got)
	}
	today := time.Now().UTC().Format(time.DateOnly)
	if raw, _ := store.Get(ctx, stateNameGrace); string(raw) != `{"since":{"bob":"`+today+`"}}` {
		t.Errorf("name grace record = %s, want bob from today", raw)
	}
	notice := p.notifier.MemberNotices[0]
	if notice.Member.KeptOut || !notice.Member.InNameGrace() || notice.Member.NameDeadline.Before(time.Now().AddDate(0, 0, 7)) {
		t.Errorf("notice member = %+v, want a deadline at least a week away", notice.Member)
	}

	p.sync(t)
	if n := len(p.notifier.MemberNotices); n != 1 {
		t.Errorf("notices during the grace period = %d, want 1", n)
	}

	// the grace period ends
	if err := store.Put(ctx, stateNameGrace, []byte(`{"since":{"bob":"2026-01-01"}}`)); err != nil {
		t.Fatal(err)
	}
	p.sync(t)
	if got := strings.Join(p.lastDesired(), ","); got != "alice" {
		t.Errorf("synced members = %s, want bob kept out once his grace period ends", got)
	}
	if n := len(p.notifier.MemberNotices); n != 2 || !p.notifier.MemberNotices[1].Member.KeptOut {
		t.Errorf("notices = %d, want a second that says bob was kept out", n)
	}
	if raw, _ := store.Get(ctx, stateNameGrace); string(raw) != `{"since":{"bob":"2026-01-01"}}` {
		t.Errorf("name grace record = %s, want bob's first day kept", raw)
	}

	// bob fixes his name
	p.github.GetUserNameFn = func(context.Context, string) (string, error) { return "Bob Jones", nil }
	p.sync(t)
	if got := strings.Join(p.lastDesired(), ","); got != "alice,Bob" {
		t.Errorf("synced members = %s, want bob back", got)
	}
	if raw, _ := store.Get(ctx, stateNameGrace); string(raw) != `{"since":{}}` {
		t.Errorf("name grace record = %s, want bob removed", raw)
	}
}

func TestMemberPolicy_NameGraceWithoutState(t *testing.T) {
	p := newPolicyHarness(t, &failingStore{}, false)
	p.withNameGrace()
	p.setKeys("alice", ed25519Key(1))
	p.sync(t)
	if got := strings.Join(p.lastDesired(), ","); got != "Bob" {
		t.Errorf("synced members = %s, want bob kept in while his grace period can't be read, and alice kept out for her key", got)
	}
	errs := p.notifier.OktaSyncs[0].PolicyErrors
	if len(errs) != 1 || !strings.Contains(errs[0], "no one was kept out of teams for their profile name") {
		t.Errorf("policy errors = %v, want the unread grace record", errs)
	}
}

func TestNoticeID(t *testing.T) {
	a := domain.PolicyViolation{Kind: domain.ViolationName, NameProblem: domain.NameMissing}
	b := domain.PolicyViolation{Kind: domain.ViolationProhibitedKey, KeyKind: domain.KeyKindSigning, KeyFingerprint: "SHA256:x"}
	id := noticeID(&domain.NonCompliantMember{Login: "Bob", Violations: []domain.PolicyViolation{a, b}})
	if id != noticeID(&domain.NonCompliantMember{Login: "bob", Violations: []domain.PolicyViolation{b, a}, Teams: []string{"new"}}) {
		t.Error("notice id depends on case, order, or teams")
	}
	if id == noticeID(&domain.NonCompliantMember{Login: "bob", Violations: []domain.PolicyViolation{a}}) {
		t.Error("notice id ignores a violation")
	}
	if id == noticeID(&domain.NonCompliantMember{Login: "bob", Violations: []domain.PolicyViolation{a, b}, KeptOut: true}) {
		t.Error("notice id ignores whether the member is kept out")
	}
	if len(id) != 8 {
		t.Errorf("notice id %q is not 8 characters", id)
	}
}
