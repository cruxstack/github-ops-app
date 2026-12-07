package notifiers

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/slack-go/slack"

	"github.com/cruxstack/github-ops-app/internal/domain"
)

func TestNotifyOktaSync(t *testing.T) {
	n, msgs := fakeSlack(t)
	result := &domain.SyncResult{Reports: []*domain.SyncReport{
		{Rule: "eng", GitHubTeam: "eng", MembersAdded: []string{"alice"}, MembersRemoved: []string{"bob"}},
		{Rule: "ops", GitHubTeam: "ops", MembersSkippedNoGHUsername: []string{"new@x.com"}},
		{Rule: "<!here>", GitHubTeam: "sec", Errors: []string{"boom <@U123> ```"}, MembersSkippedNoGHUsername: []string{"new@x.com"}},
		{Rule: "data", Errors: []string{"failed to match okta groups"}},
	}}

	if err := n.NotifyOktaSync(context.Background(), result, "acme"); err != nil {
		t.Fatal(err)
	}
	if len(msgs()) != 2 {
		t.Fatalf("posted %d messages, want the report and its thread", len(msgs()))
	}
	main, thread := msgs()[0], msgs()[1]
	checkLimits(t, main)
	checkLimits(t, thread)
	if main.Channel != "C_SYNC" || main.ThreadTS != "" {
		t.Errorf("report posted to %q in thread %q, want the okta sync channel", main.Channel, main.ThreadTS)
	}
	if thread.Channel != "C1" || thread.ThreadTS != "1.2" {
		t.Errorf("details posted to %q in thread %q, want a reply to the report", thread.Channel, thread.ThreadTS)
	}

	text := main.allText()
	for _, want := range []string{
		"Finished With Errors",
		"<https://ghe.example.com/orgs/acme/teams/eng|eng> (+1, -1)",
		// errors are in a code block, escaped, and labeled by team or rule
		"*Errors*\\n```\\nsec: boom &lt;@U123&gt; '''\\nrule data: failed to match okta groups\\n```",
		"In the thread: who was added and removed, 1 unchanged team, 1 skipped member",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("report lacks %q: %s", want, text)
		}
	}
	for _, notWant := range []string{"No Changes", "new@x.com", "Out Of Compliance"} {
		if strings.Contains(text, notWant) {
			t.Errorf("report has %q, which belongs in the thread or isn't configured: %s", notWant, text)
		}
	}

	details := thread.allText()
	for _, want := range []string{
		"<https://ghe.example.com/orgs/acme/teams/eng|eng>: added `alice`; removed `bob`",
		"*Teams With No Changes*\\n• <https://ghe.example.com/orgs/acme/teams/ops|ops>",
		"new@x.com",
	} {
		if !strings.Contains(details, want) {
			t.Errorf("thread lacks %q: %s", want, details)
		}
	}
	if strings.Count(details, "new@x.com") != 1 {
		t.Error("a member skipped in two groups is listed twice")
	}
	if strings.Contains(details, "Errors") {
		t.Error("errors are in the thread")
	}

	if n.NotifyOktaSync(context.Background(), &domain.SyncResult{}, "acme") != nil || len(msgs()) != 2 {
		t.Error("empty result posted a message")
	}
}

func TestNotifyOktaSync_NothingForTheThread(t *testing.T) {
	n, msgs := fakeSlack(t)
	result := &domain.SyncResult{Reports: []*domain.SyncReport{{Rule: "eng", Errors: []string{"failed"}}}}
	if err := n.NotifyOktaSync(context.Background(), result, "acme"); err != nil {
		t.Fatal(err)
	}
	if len(msgs()) != 1 || strings.Contains(msgs()[0].allText(), "thread") {
		t.Errorf("posted %d messages, want only the report, which mentions no thread", len(msgs()))
	}
}

func TestNotifyOktaSync_MemberPolicy(t *testing.T) {
	n, msgs := fakeSlack(t)
	result := &domain.SyncResult{
		Reports: []*domain.SyncReport{{Rule: "eng", GitHubTeam: "eng", MembersRemoved: []string{"bob"}, MembersNonCompliant: []string{"bob"}}},
		Policy:  domain.MemberPolicy{Name: domain.NamePresent, Enforce: true},
		NonCompliant: []*domain.NonCompliantMember{{
			Login:      "bob",
			Violations: []domain.PolicyViolation{{Kind: domain.ViolationName, NameProblem: domain.NameIncomplete, Name: "<!channel>"}},
			Teams:      []string{"eng"},
			KeptOut:    true,
		}, {
			Login:        "dave",
			Violations:   []domain.PolicyViolation{{Kind: domain.ViolationName, NameProblem: domain.NameMissing}},
			Teams:        []string{"eng"},
			NameDeadline: time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC),
		}},
		PolicyErrors: []string{"failed to list ssh keys of github user 'carol': timeout"},
	}
	if err := n.NotifyOktaSync(context.Background(), result, "acme"); err != nil {
		t.Fatal(err)
	}
	main, thread := msgs()[0].allText(), msgs()[1].allText()
	for _, want := range []string{
		"*Out Of Compliance*\\n2 (1 in grace period)",
		"*Member Policy*\\nEnforced",
		"member policy: failed to list ssh keys of github user 'carol'",
		"2 members out of compliance",
	} {
		if !strings.Contains(main, want) {
			t.Errorf("report lacks %q: %s", want, main)
		}
	}
	for _, want := range []string{
		"*Out Of Compliance* (kept out of the teams listed)\\n• `bob`: profile name '&lt;!channel&gt;' has no last name (<https://ghe.example.com/orgs/acme/teams/eng|eng>)",
		"*Out Of Compliance: Grace Period* (still in the teams listed)\\n• `dave`: no profile name (<https://ghe.example.com/orgs/acme/teams/eng|eng>) until <!date^1797724800^",
	} {
		if !strings.Contains(thread, want) {
			t.Errorf("thread lacks %q: %s", want, thread)
		}
	}

	result.Policy.Enforce = false
	result.NonCompliant[0].KeptOut, result.NonCompliant[1].NameDeadline = false, time.Time{}
	if err := n.NotifyOktaSync(context.Background(), result, "acme"); err != nil {
		t.Fatal(err)
	}
	thread = msgs()[3].allText()
	if !strings.Contains(msgs()[2].allText(), "Report only") || !strings.Contains(thread, "(not enforced)") ||
		strings.Contains(thread, "Grace Period") || strings.Count(thread, "• `") != 2 {
		t.Errorf("a policy that isn't enforced is not shown as report only: %s", thread)
	}
}

func TestNotifyOktaSync_LargeReportFitsSlackLimits(t *testing.T) {
	n, msgs := fakeSlack(t)
	result := &domain.SyncResult{}
	for i := range 400 {
		r := &domain.SyncReport{Rule: fmt.Sprint("rule-", i), GitHubTeam: fmt.Sprintf("team-with-a-long-name-%03d", i)}
		if i%2 == 0 {
			r.MembersAdded = []string{"someone"}
			r.Errors = []string{strings.Repeat("x", 200)}
		}
		if i%3 == 0 {
			r.MembersSkippedNoGHUsername = []string{fmt.Sprintf("user-%03d@example.com", i)}
		}
		result.Reports = append(result.Reports, r)
	}

	if err := n.NotifyOktaSync(context.Background(), result, "acme"); err != nil {
		t.Fatal(err)
	}
	for _, p := range msgs() {
		checkLimits(t, p)
	}
	if !strings.Contains(msgs()[0].allText(), "...and 100 more") {
		t.Error("long list in the report was not summarized")
	}
	if !strings.Contains(msgs()[1].allText(), "...and 100 more") {
		t.Error("long list in the thread was not summarized")
	}
}

func TestCodeSections(t *testing.T) {
	lines := []string{strings.Repeat("a", 5000), "short", strings.Repeat("b", 2000), strings.Repeat("c", 2000)}
	blocks := codeSections("*Errors*", lines)
	if len(blocks) != 3 {
		t.Fatalf("got %d sections, want 3", len(blocks))
	}
	for i, b := range blocks {
		text := b.(*slack.SectionBlock).Text.Text
		if len(text) > maxSectionText {
			t.Errorf("section %d is %d characters", i, len(text))
		}
		if strings.Count(text, codeFence) != 2 || !strings.HasSuffix(text, "\n"+codeFence) {
			t.Errorf("section %d is not one whole code block: %.40q", i, text)
		}
	}
	if !strings.HasPrefix(blocks[0].(*slack.SectionBlock).Text.Text, "*Errors*\n```\naaa") {
		t.Error("the first section does not start with the heading")
	}
	if codeSections("*Errors*", nil) != nil {
		t.Error("no lines made sections")
	}
	if got := codeText("one\n  two\t```three"); got != "one two '''three" {
		t.Errorf("codeText = %q", got)
	}
}

func TestNotifyMember(t *testing.T) {
	n, msgs := fakeSlack(t)
	notice := &domain.PolicyNotice{
		Member: &domain.NonCompliantMember{
			Login: "bob",
			Email: "bob@example.com",
			Violations: []domain.PolicyViolation{
				{Kind: domain.ViolationProhibitedKey, KeyKind: domain.KeyKindAuthentication, KeyType: "ed25519", KeyFingerprint: "SHA256:abc"},
				{Kind: domain.ViolationProhibitedKey, KeyKind: domain.KeyKindSigning, KeyType: "rsa-2048", KeyTitle: "<laptop>", KeyFingerprint: "SHA256:def"},
				{Kind: domain.ViolationName, NameProblem: domain.NameNoLastName, Name: "Bob S", Expected: "Smith"},
			},
			Teams:   []string{"eng", "ops"},
			KeptOut: true,
		},
		GitHubOrg:        "acme",
		NameRequirement:  domain.NameLastName,
		SuggestedKeyType: "ecdsa-sk",
		SecurityKeyType:  "ecdsa-sk",
	}
	if err := n.NotifyMember(context.Background(), notice); err != nil {
		t.Fatal(err)
	}
	p := msgs()[0]
	checkLimits(t, p)
	if p.Channel != "U0BOB" {
		t.Errorf("notice posted to %q, want bob's user id", p.Channel)
	}
	text := p.allText()
	for _, want := range []string{
		"<https://ghe.example.com/bob|bob>",
		"you won't be added to, or kept in, these teams: <https://ghe.example.com/orgs/acme/teams/eng|eng>, <https://ghe.example.com/orgs/acme/teams/ops|ops>. You stay a member of the organization.",
		"• Authentication key `SHA256:abc` (ed25519)",
		"• Signing key *&lt;laptop&gt;* `SHA256:def` (rsa-2048)",
		"<https://ghe.example.com/settings/keys|",
		`*Create a new SSH key*\n1. Create a key of an allowed type with ` + "`" + `ssh-keygen -t ecdsa-sk -C \"bob@example.com\"` + "`" + `, and choose a passphrase when it asks.`,
		"keeps the key on a hardware security key",
		"answer `y` only if you no longer use that key anywhere",
		"\\n2. Copy the public key it saved, which `cat ~/.ssh/id_ecdsa_sk.pub` prints.",
		"\\n3. Add it in <https://ghe.example.com/settings/ssh/new|New SSH key> with the key type *Authentication Key*, then again with *Signing Key*.",
		"\\n4. Check that you can connect: `ssh -T git@ghe.example.com`",
		"\\n5. Sign commits with it: `git config --global gpg.format ssh` and `git config --global user.signingkey ~/.ssh/id_ecdsa_sk.pub`",
		"doesn't include your last name, *Smith*",
		"<https://ghe.example.com/settings/profile|",
		"the one you go by",
		"added back to your teams at the next sync",
		"Questions? Ask in <#C0HELP>.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("notice lacks %q: %s", want, text)
		}
	}

	if strings.Contains(text, "you can use") {
		t.Error("notice offers a security key type in place of the security key type it suggests")
	}

	// a key to push with, and a type that needs no security key
	notice.SuggestedKeyType = "rsa-4096"
	notice.Member.Violations = notice.Member.Violations[:1]
	if err := n.NotifyMember(context.Background(), notice); err != nil {
		t.Fatal(err)
	}
	text = msgs()[1].allText()
	for _, want := range []string{
		`ssh-keygen -t rsa -b 4096 -C \"bob@example.com\"`,
		"With a hardware security key, you can use `ssh-keygen -t ecdsa-sk` instead, to keep the key on it.",
		"`cat ~/.ssh/id_rsa.pub`",
		"with the key type *Authentication Key*.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("notice lacks %q: %s", want, text)
		}
	}
	if strings.Contains(text, "Signing Key") || strings.Contains(text, "signingkey") {
		t.Errorf("notice about a key to push with says how to sign commits: %s", text)
	}

	// a profile name, before or without a grace period
	notice.Member.KeptOut = false
	notice.Member.Violations = []domain.PolicyViolation{{Kind: domain.ViolationName, NameProblem: domain.NameMissing}}
	if err := n.NotifyMember(context.Background(), notice); err != nil {
		t.Fatal(err)
	}
	text = msgs()[2].allText()
	if !strings.Contains(text, "Please fix it soon to keep your access") || strings.Contains(text, "SSH key") || strings.Contains(text, "added back") {
		t.Errorf("name notice without a grace period = %s", text)
	}
	notice.Member.NameDeadline = time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	if err := n.NotifyMember(context.Background(), notice); err != nil {
		t.Fatal(err)
	}
	text = msgs()[3].allText()
	if !strings.Contains(text, "Fix it by <!date^1797724800^{date_short_pretty} at {time}|Dec 20, 2026 00:00 UTC> to keep your access") {
		t.Errorf("name notice in a grace period = %s", text)
	}
}

func TestNotifyMember_NotFound(t *testing.T) {
	n, msgs := fakeSlack(t)
	for _, email := range []string{"nobody@example.com", ""} {
		notice := &domain.PolicyNotice{Member: &domain.NonCompliantMember{Login: "carol", Email: email}}
		if err := n.NotifyMember(context.Background(), notice); !errors.Is(err, domain.ErrRecipientNotFound) {
			t.Errorf("email %q: error = %v, want ErrRecipientNotFound", email, err)
		}
	}
	if len(msgs()) != 0 {
		t.Error("a notice was posted without a recipient")
	}
}

func TestKeygenCommand(t *testing.T) {
	tests := map[string]string{
		"":           "",
		"ed25519":    "ssh-keygen -t ed25519",
		"ed25519-sk": "ssh-keygen -t ed25519-sk",
		"ecdsa-sk":   "ssh-keygen -t ecdsa-sk",
		"ecdsa-256":  "ssh-keygen -t ecdsa -b 256",
		"ecdsa-521":  "ssh-keygen -t ecdsa -b 521",
		"rsa-4096":   "ssh-keygen -t rsa -b 4096",
	}
	for in, want := range tests {
		if got := keygenCommand(in); got != want {
			t.Errorf("keygenCommand(%q) = %q, want %q", in, got, want)
		}
	}
	files := map[string]string{
		"ed25519":    "id_ed25519",
		"ed25519-sk": "id_ed25519_sk",
		"ecdsa-sk":   "id_ecdsa_sk",
		"ecdsa-256":  "id_ecdsa",
		"ecdsa-521":  "id_ecdsa",
		"rsa-4096":   "id_rsa",
	}
	for in, want := range files {
		if got := keyFile(in); got != want {
			t.Errorf("keyFile(%q) = %q, want %q", in, got, want)
		}
	}
}
