// Package policy checks group members' GitHub accounts against the member
// policy: SSH key types they may not have, and the name their profile must
// show.
package policy

import (
	"context"
	"fmt"

	"github.com/cruxstack/github-ops-app/internal/domain"
)

// Checker checks GitHub accounts against a member policy. Implements
// domain.MemberChecker.
type Checker struct {
	github domain.GitHubClient
	policy domain.MemberPolicy
}

var _ domain.MemberChecker = (*Checker)(nil)

// NewChecker creates a Checker. It makes no API calls.
func NewChecker(github domain.GitHubClient, policy domain.MemberPolicy) *Checker {
	return &Checker{github: github, policy: policy}
}

// CheckMember returns every way a member's GitHub account fails the
// policy. It reads only what the policy needs: the account's SSH keys when
// key types are prohibited, and its profile name when a name is required.
// Keys of types the policy doesn't know are allowed.
func (c *Checker) CheckMember(ctx context.Context, login string, profile domain.UserProfile) ([]domain.PolicyViolation, error) {
	var violations []domain.PolicyViolation

	if len(c.policy.ProhibitedKeys) > 0 {
		keys, err := c.github.ListUserSSHKeys(ctx, login)
		if err != nil {
			return nil, err
		}
		for _, k := range keys {
			key, err := parseSSHKey(k.Key)
			if err != nil {
				return nil, fmt.Errorf("failed to read %s key %d of github user '%s': %w", k.Kind, k.ID, login, err)
			}
			if _, prohibited := c.policy.ProhibitsKey(key.Type, key.Bits); !prohibited {
				continue
			}
			violations = append(violations, domain.PolicyViolation{
				Kind:           domain.ViolationProhibitedKey,
				KeyKind:        k.Kind,
				KeyType:        domain.KeyTypeName(key.Type, key.Bits),
				KeyTitle:       k.Title,
				KeyFingerprint: key.Fingerprint,
			})
		}
	}

	if c.policy.Name != "" {
		name, err := c.github.GetUserName(ctx, login)
		if err != nil {
			return nil, err
		}
		if v, ok := checkName(c.policy.Name, name, profile); !ok {
			violations = append(violations, v)
		}
	}
	return violations, nil
}
