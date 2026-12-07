package domain

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Profile name requirements of the member policy.
const (
	// NamePresent requires a first and a last name.
	NamePresent = "present"
	// NameLastName also requires the last name in Okta.
	NameLastName = "last-name"
	// NameFullName also requires the first name, or nickname, and the last
	// name in Okta.
	NameFullName = "full-name"
)

// IsNameRequirement returns true if s is one of the name requirements.
func IsNameRequirement(s string) bool {
	return s == NamePresent || s == NameLastName || s == NameFullName
}

// SSH key types, by the names ssh-keygen gives them.
const (
	KeyTypeDSA       = "dsa"
	KeyTypeRSA       = "rsa"
	KeyTypeECDSA     = "ecdsa"
	KeyTypeECDSASK   = "ecdsa-sk"
	KeyTypeEd25519   = "ed25519"
	KeyTypeEd25519SK = "ed25519-sk"
)

// keyTypes are the known key types; the sized ones take a size in a rule.
var keyTypes = map[string]bool{
	KeyTypeDSA:       false,
	KeyTypeRSA:       true,
	KeyTypeECDSA:     true,
	KeyTypeECDSASK:   false,
	KeyTypeEd25519:   false,
	KeyTypeEd25519SK: false,
}

// ecdsaSizes are the curve sizes of ecdsa keys.
var ecdsaSizes = []int{256, 384, 521}

// KeyTypeName names a key of a type and size as rules and reports do, such
// as "rsa-2048" or "ed25519".
func KeyTypeName(keyType string, bits int) string {
	if keyTypes[keyType] && bits > 0 {
		return fmt.Sprintf("%s-%d", keyType, bits)
	}
	return keyType
}

// KeyRule prohibits a type of SSH key, or only its keys up to a size.
type KeyRule struct {
	Type string
	// MaxBits limits the rule to keys of at most this many bits; 0 means
	// every size.
	MaxBits int
}

func (r KeyRule) String() string {
	return KeyTypeName(r.Type, r.MaxBits)
}

// Matches returns true if the rule prohibits a key of the given type and
// size.
func (r KeyRule) Matches(keyType string, bits int) bool {
	return r.Type == keyType && (r.MaxBits == 0 || bits <= r.MaxBits)
}

// MarshalText writes the rule as ParseKeyRule reads it.
func (r KeyRule) MarshalText() ([]byte, error) {
	return []byte(r.String()), nil
}

// ParseKeyRule parses a prohibited key type: a type such as "ed25519" or
// "rsa", or a sized type and its largest prohibited size, such as
// "rsa-2048", which prohibits RSA keys of 2048 bits or fewer.
func ParseKeyRule(s string) (KeyRule, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if _, ok := keyTypes[s]; ok {
		return KeyRule{Type: s}, nil
	}
	i := strings.LastIndex(s, "-")
	if i < 0 {
		return KeyRule{}, fmt.Errorf("unknown key type %q: use dsa, rsa, ecdsa, ecdsa-sk, ed25519, ed25519-sk, or a size such as rsa-2048", s)
	}
	keyType, size := s[:i], s[i+1:]
	sized, ok := keyTypes[keyType]
	if !ok {
		return KeyRule{}, fmt.Errorf("unknown key type %q: use dsa, rsa, ecdsa, ecdsa-sk, ed25519, ed25519-sk, or a size such as rsa-2048", s)
	}
	if !sized {
		return KeyRule{}, fmt.Errorf("key type %q: %s keys have no size to limit", s, keyType)
	}
	bits, err := strconv.Atoi(size)
	if err != nil || bits <= 0 {
		return KeyRule{}, fmt.Errorf("key type %q: %q is not a size in bits", s, size)
	}
	if keyType == KeyTypeECDSA && !slices.Contains(ecdsaSizes, bits) {
		return KeyRule{}, fmt.Errorf("key type %q: ecdsa keys are 256, 384, or 521 bits", s)
	}
	return KeyRule{Type: keyType, MaxBits: bits}, nil
}

// MemberPolicy is what group members' GitHub accounts must meet to be
// synced to teams.
type MemberPolicy struct {
	// ProhibitedKeys are the SSH key types members may not have, as
	// authentication or signing keys.
	ProhibitedKeys []KeyRule
	// Name is the profile name requirement: NamePresent, NameLastName,
	// NameFullName, or "" for none.
	Name string
	// Enforce keeps members who fail the policy out of synced teams.
	// Otherwise they are only reported.
	Enforce bool
	// NameGraceDays is how many days members who fail the name requirement
	// keep their access before they are kept out of teams; 0 keeps them out
	// at once. It needs Enforce.
	NameGraceDays int
}

// Enabled returns true if the policy requires anything.
func (p MemberPolicy) Enabled() bool {
	return len(p.ProhibitedKeys) > 0 || p.Name != ""
}

// Validate reports every problem with the policy.
func (p MemberPolicy) Validate() error {
	var errs []error
	if p.Name != "" && !IsNameRequirement(p.Name) {
		errs = append(errs, fmt.Errorf("invalid name requirement %q: must be %q, %q, or %q", p.Name, NamePresent, NameLastName, NameFullName))
	}
	for _, rule := range p.ProhibitedKeys {
		if _, err := ParseKeyRule(rule.String()); err != nil {
			errs = append(errs, err)
		}
	}
	switch {
	case p.NameGraceDays < 0:
		errs = append(errs, fmt.Errorf("invalid name grace period of %d days: must not be negative", p.NameGraceDays))
	case p.NameGraceDays > 0 && p.Name == "":
		errs = append(errs, errors.New("name grace period requires a name requirement"))
	case p.NameGraceDays > 0 && !p.Enforce:
		errs = append(errs, errors.New("name grace period requires an enforced policy"))
	}
	return errors.Join(errs...)
}

// HasNameGrace returns true if members who fail the name requirement keep
// their access for a while.
func (p MemberPolicy) HasNameGrace() bool {
	return p.Enforce && p.Name != "" && p.NameGraceDays > 0
}

// NameDeadline returns when the grace period of a member first found
// failing the name requirement on the day of since ends: at the start of
// the day, in UTC, after NameGraceDays whole days, so it is never shorter.
func (p MemberPolicy) NameDeadline(since time.Time) time.Time {
	y, m, d := since.UTC().Date()
	return time.Date(y, m, d+p.NameGraceDays+1, 0, 0, 0, 0, time.UTC)
}

// ProhibitsKey returns the rule that prohibits a key of the given type and
// size, if any.
func (p MemberPolicy) ProhibitsKey(keyType string, bits int) (KeyRule, bool) {
	for _, rule := range p.ProhibitedKeys {
		if rule.Matches(keyType, bits) {
			return rule, true
		}
	}
	return KeyRule{}, false
}

// keyCandidate is a key type and size to suggest.
type keyCandidate struct {
	keyType string
	bits    int
}

// SuggestedKeyType returns a key type the policy allows to create in place
// of prohibited ones: RSA 4096, or, when the policy prohibits it, ECDSA on
// the P-256 curve or a larger one, then ECDSA on a hardware security key.
// It returns "" if the policy prohibits all of them. Ed25519 types are
// never suggested.
func (p MemberPolicy) SuggestedKeyType() string {
	return p.firstAllowed(
		keyCandidate{KeyTypeRSA, 4096},
		keyCandidate{KeyTypeECDSA, 256},
		keyCandidate{KeyTypeECDSA, 384},
		keyCandidate{KeyTypeECDSA, 521},
		keyCandidate{KeyTypeECDSASK, 256},
	)
}

// SuggestedSecurityKeyType returns "ecdsa-sk", a P-256 key type that keeps
// the key on a hardware security key, if the policy allows it, or "".
func (p MemberPolicy) SuggestedSecurityKeyType() string {
	return p.firstAllowed(keyCandidate{KeyTypeECDSASK, 256})
}

// firstAllowed returns the name of the first candidate the policy allows.
func (p MemberPolicy) firstAllowed(candidates ...keyCandidate) string {
	for _, c := range candidates {
		if _, prohibited := p.ProhibitsKey(c.keyType, c.bits); !prohibited {
			return KeyTypeName(c.keyType, c.bits)
		}
	}
	return ""
}

// IsSecurityKeyType returns true if a key type, such as "ed25519-sk",
// keeps the key on a hardware security key.
func IsSecurityKeyType(keyType string) bool {
	return keyType == KeyTypeEd25519SK || keyType == KeyTypeECDSASK
}

// SSH key kinds on a GitHub account.
const (
	KeyKindAuthentication = "authentication"
	KeyKindSigning        = "signing"
)

// SSHKey is a public SSH key on a GitHub account.
type SSHKey struct {
	ID int64
	// Kind is KeyKindAuthentication or KeyKindSigning.
	Kind string
	// Title is the key's name. GitHub shows it only for signing keys.
	Title string
	// Key is the key in authorized_keys form, such as "ssh-ed25519 AAAA...".
	Key string
}

// Member policy violation kinds.
const (
	ViolationProhibitedKey = "prohibited_key"
	ViolationName          = "name"
)

// Profile name problems.
const (
	// NameMissing is a profile with no name.
	NameMissing = "missing"
	// NameIncomplete is a name with no last name.
	NameIncomplete = "incomplete"
	// NameNoLastName is a name without the last name in Okta.
	NameNoLastName = "no_okta_last_name"
	// NameNoFirstName is a name without the first name, or nickname, in
	// Okta.
	NameNoFirstName = "no_okta_first_name"
)

// fingerprintPrefix starts a SHA256 key fingerprint.
const fingerprintPrefix = "SHA256:"

// PolicyViolation is one way a member's GitHub account fails the member
// policy.
type PolicyViolation struct {
	Kind string

	// KeyKind, KeyType, KeyTitle, and KeyFingerprint describe a prohibited
	// key. KeyType names its type and size, such as "rsa-2048", and
	// KeyFingerprint is its SHA256 fingerprint, as GitHub shows it.
	KeyKind        string
	KeyType        string
	KeyTitle       string
	KeyFingerprint string

	// NameProblem is one of the name problems, Name is the profile name,
	// and Expected is the Okta name it lacks.
	NameProblem string
	Name        string
	Expected    string
}

// String describes the violation in a few words, for reports.
func (v PolicyViolation) String() string {
	switch v.Kind {
	case ViolationProhibitedKey:
		s := fmt.Sprintf("%s %s key", v.KeyType, v.KeyKind)
		if v.KeyTitle != "" {
			return fmt.Sprintf("%s '%s'", s, v.KeyTitle)
		}
		return s + " " + shortFingerprint(v.KeyFingerprint)
	case ViolationName:
		switch v.NameProblem {
		case NameMissing:
			return "no profile name"
		case NameIncomplete:
			return fmt.Sprintf("profile name '%s' has no last name", v.Name)
		case NameNoLastName:
			return fmt.Sprintf("profile name '%s' lacks last name '%s'", v.Name, v.Expected)
		case NameNoFirstName:
			return fmt.Sprintf("profile name '%s' lacks first name '%s'", v.Name, v.Expected)
		}
	}
	return v.Kind
}

// Key identifies the violation, so a member is told again only when what
// they must fix changes.
func (v PolicyViolation) Key() string {
	if v.Kind == ViolationProhibitedKey {
		return strings.Join([]string{v.Kind, v.KeyKind, v.KeyFingerprint}, "|")
	}
	return strings.Join([]string{v.Kind, v.NameProblem, v.Name, v.Expected}, "|")
}

// shortFingerprint shortens a SHA256 fingerprint to tell keys apart in a
// report.
func shortFingerprint(fp string) string {
	const keep = len(fingerprintPrefix) + 8
	if len(fp) <= keep {
		return fp
	}
	return fp[:keep] + "…"
}

// NonCompliantMember is a group member whose GitHub account fails the
// member policy.
type NonCompliantMember struct {
	Login string
	// Email is their Okta email, to find them in Slack.
	Email      string
	Violations []PolicyViolation
	// Teams are the synced teams they were kept out of, or would be if the
	// policy were enforced.
	Teams []string
	// KeptOut is true when they were kept out of Teams: the policy is
	// enforced, and they fail it other than by a profile name whose grace
	// period hasn't ended.
	KeptOut bool
	// NameDeadline is when their grace period to fix their profile name
	// ends, or zero when they have none.
	NameDeadline time.Time
}

// InNameGrace returns true if the member keeps their teams only because
// the grace period for their profile name hasn't ended.
func (m *NonCompliantMember) InNameGrace() bool {
	return !m.KeptOut && !m.NameDeadline.IsZero()
}

// PolicyNotice tells a member how their GitHub account fails the member
// policy and how to fix it.
type PolicyNotice struct {
	Member    *NonCompliantMember
	GitHubOrg string
	// NameRequirement is the policy's name requirement.
	NameRequirement string
	// SuggestedKeyType is a key type the policy allows, or "".
	SuggestedKeyType string
	// SecurityKeyType is a key type the policy allows that keeps the key on
	// a hardware security key, or "".
	SecurityKeyType string
}
