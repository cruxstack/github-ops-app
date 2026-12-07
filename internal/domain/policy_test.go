package domain

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestParseKeyRule(t *testing.T) {
	valid := map[string]KeyRule{
		"ed25519":    {Type: KeyTypeEd25519},
		"ED25519-SK": {Type: KeyTypeEd25519SK},
		"ecdsa-sk":   {Type: KeyTypeECDSASK},
		"dsa":        {Type: KeyTypeDSA},
		"rsa":        {Type: KeyTypeRSA},
		"rsa-2048":   {Type: KeyTypeRSA, MaxBits: 2048},
		"ecdsa-384":  {Type: KeyTypeECDSA, MaxBits: 384},
	}
	for in, want := range valid {
		got, err := ParseKeyRule(" " + in + " ")
		if err != nil || got != want {
			t.Errorf("ParseKeyRule(%q) = %+v, %v; want %+v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "ssh-rsa", "rsa-", "rsa-big", "rsa-0", "rsa--1", "ed25519-256", "ecdsa-300", "foo-2048"} {
		if got, err := ParseKeyRule(in); err == nil {
			t.Errorf("ParseKeyRule(%q) = %+v, want an error", in, got)
		}
	}
}

func TestKeyRule(t *testing.T) {
	rsa2048 := KeyRule{Type: KeyTypeRSA, MaxBits: 2048}
	if !rsa2048.Matches(KeyTypeRSA, 2048) || !rsa2048.Matches(KeyTypeRSA, 1024) {
		t.Error("rsa-2048 does not match rsa keys of 2048 bits or fewer")
	}
	if rsa2048.Matches(KeyTypeRSA, 3072) || rsa2048.Matches(KeyTypeECDSA, 256) {
		t.Error("rsa-2048 matches a larger rsa key or another type")
	}
	ed := KeyRule{Type: KeyTypeEd25519}
	if !ed.Matches(KeyTypeEd25519, 256) || ed.Matches(KeyTypeEd25519SK, 256) {
		t.Error("ed25519 must match ed25519 keys and not security keys")
	}
	raw, err := json.Marshal([]KeyRule{rsa2048, ed})
	if err != nil || string(raw) != `["rsa-2048","ed25519"]` {
		t.Errorf("rules marshal to %s, %v", raw, err)
	}
}

func TestMemberPolicy(t *testing.T) {
	if (MemberPolicy{Enforce: true}).Enabled() {
		t.Error("a policy that requires nothing is enabled")
	}
	if !(MemberPolicy{Name: NamePresent}).Enabled() || !(MemberPolicy{ProhibitedKeys: []KeyRule{{Type: KeyTypeDSA}}}).Enabled() {
		t.Error("a policy that requires something is not enabled")
	}
	if err := (MemberPolicy{Name: "nope", ProhibitedKeys: []KeyRule{{Type: "nope"}}}).Validate(); err == nil ||
		!strings.Contains(err.Error(), "name requirement") || !strings.Contains(err.Error(), "unknown key type") {
		t.Errorf("Validate = %v, want both problems", err)
	}
	for _, p := range []MemberPolicy{
		{Name: NamePresent, Enforce: true, NameGraceDays: -1},
		{ProhibitedKeys: []KeyRule{{Type: KeyTypeDSA}}, Enforce: true, NameGraceDays: 7},
		{Name: NamePresent, NameGraceDays: 7},
	} {
		if p.Validate() == nil {
			t.Errorf("Validate(%+v) accepted a grace period it can't apply", p)
		}
	}
	grace := MemberPolicy{Name: NameLastName, Enforce: true, NameGraceDays: 7}
	if grace.Validate() != nil || !grace.HasNameGrace() || (MemberPolicy{Name: NameLastName, Enforce: true}).HasNameGrace() {
		t.Error("HasNameGrace is wrong")
	}
	// the grace period ends at the start of a day, after whole days
	for _, since := range []string{"2026-12-06T00:00:00Z", "2026-12-06T23:59:00Z", "2026-12-06T20:00:00-05:00"} {
		at, _ := time.Parse(time.RFC3339, since)
		want := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
		if at.UTC().Day() == 7 {
			want = want.AddDate(0, 0, 1)
		}
		if got := grace.NameDeadline(at); !got.Equal(want) {
			t.Errorf("NameDeadline(%s) = %s, want %s", since, got, want)
		}
	}

	suggest := func(rules ...string) string {
		var p MemberPolicy
		for _, r := range rules {
			rule, err := ParseKeyRule(r)
			if err != nil {
				t.Fatal(err)
			}
			p.ProhibitedKeys = append(p.ProhibitedKeys, rule)
		}
		return p.SuggestedKeyType()
	}
	tests := []struct {
		rules []string
		want  string
	}{
		{nil, "rsa-4096"},
		{[]string{"ed25519", "rsa-2048"}, "rsa-4096"},
		{[]string{"rsa-4096"}, "ecdsa-256"},
		{[]string{"rsa", "ecdsa-256"}, "ecdsa-384"},
		{[]string{"rsa", "ecdsa-384"}, "ecdsa-521"},
		{[]string{"ecdsa", "rsa"}, "ecdsa-sk"},
		// ed25519 types are never suggested, even when they are all that's left
		{[]string{"ecdsa", "rsa", "ecdsa-sk", "dsa"}, ""},
	}
	for _, tt := range tests {
		if got := suggest(tt.rules...); got != tt.want {
			t.Errorf("SuggestedKeyType(%v) = %q, want %q", tt.rules, got, tt.want)
		}
	}
	if got := (MemberPolicy{}).SuggestedSecurityKeyType(); got != "ecdsa-sk" {
		t.Errorf("SuggestedSecurityKeyType = %q, want ecdsa-sk", got)
	}
	if got := (MemberPolicy{ProhibitedKeys: []KeyRule{{Type: KeyTypeECDSASK}}}).SuggestedSecurityKeyType(); got != "" {
		t.Errorf("SuggestedSecurityKeyType = %q, want none: ed25519-sk is never suggested", got)
	}
	if !IsSecurityKeyType("ed25519-sk") || IsSecurityKeyType("ed25519") {
		t.Error("IsSecurityKeyType is wrong")
	}
}

func TestPolicyViolation(t *testing.T) {
	key := PolicyViolation{Kind: ViolationProhibitedKey, KeyKind: KeyKindAuthentication, KeyType: "rsa-2048",
		KeyFingerprint: "SHA256:d6axFaB6QkzYHC326WnoPeJxUG+Hqm6+laOOr3Bn7r4"}
	if got := key.String(); got != "rsa-2048 authentication key SHA256:d6axFaB6…" {
		t.Errorf("String = %q", got)
	}
	key.KeyTitle = "laptop"
	if got := key.String(); got != "rsa-2048 authentication key 'laptop'" {
		t.Errorf("String with a title = %q", got)
	}
	retitled := key
	retitled.KeyTitle = "work"
	if key.Key() != retitled.Key() {
		t.Error("a key's title changed its identity")
	}

	names := map[string]PolicyViolation{
		"no profile name":                                  {Kind: ViolationName, NameProblem: NameMissing},
		"profile name 'Bob' has no last name":              {Kind: ViolationName, NameProblem: NameIncomplete, Name: "Bob"},
		"profile name 'Bob Smith' lacks last name 'Jones'": {Kind: ViolationName, NameProblem: NameNoLastName, Name: "Bob Smith", Expected: "Jones"},
		"profile name 'Bob Smith' lacks first name 'Rob'":  {Kind: ViolationName, NameProblem: NameNoFirstName, Name: "Bob Smith", Expected: "Rob"},
	}
	for want, v := range names {
		if got := v.String(); got != want {
			t.Errorf("String = %q, want %q", got, want)
		}
	}
}

func TestSyncResult_PolicyHelpers(t *testing.T) {
	r := &SyncResult{Reports: []*SyncReport{{GitHubTeam: "eng"}}}
	if r.HasErrors() {
		t.Error("result without errors has errors")
	}
	r.PolicyErrors = []string{"failed to list keys"}
	if !r.HasErrors() {
		t.Error("policy errors don't count as errors")
	}
	r.NonCompliant = []*NonCompliantMember{{Login: "Bob"}}
	if !r.IsNonCompliant("bob") || r.IsNonCompliant("alice") {
		t.Error("IsNonCompliant is wrong")
	}
	m := &NonCompliantMember{NameDeadline: time.Now()}
	if !m.InNameGrace() {
		t.Error("a member with a name deadline who isn't kept out is not in grace")
	}
	m.KeptOut = true
	if m.InNameGrace() {
		t.Error("a member kept out is in grace")
	}
	g := &GroupInfo{Profiles: map[string]UserProfile{"bob": {Email: "b@x.com"}}}
	if g.Profile("BOB").Email != "b@x.com" || g.Profile("alice") != (UserProfile{}) {
		t.Error("Profile does not look up lowercased logins")
	}
}
