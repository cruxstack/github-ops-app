package client

import (
	"context"
	"fmt"

	"github.com/google/go-github/v93/github"

	"github.com/cruxstack/github-ops-app/internal/domain"
)

// GetUserName returns the name on a user's public GitHub profile, or "" if
// they have not set one.
func (c *Client) GetUserName(ctx context.Context, login string) (string, error) {
	if !domain.IsValidGitHubLogin(login) {
		return "", fmt.Errorf("failed to fetch github user '%s': invalid login", login)
	}
	user, _, err := c.gh.Users.Get(ctx, login)
	if err != nil {
		return "", fmt.Errorf("failed to fetch github user '%s': %w", login, err)
	}
	return user.GetName(), nil
}

// ListUserSSHKeys returns a user's public SSH authentication keys, which
// they push with, and their SSH signing keys, which they sign commits with.
// Both lists are public, so the app needs no permission to read them.
func (c *Client) ListUserSSHKeys(ctx context.Context, login string) ([]domain.SSHKey, error) {
	if !domain.IsValidGitHubLogin(login) {
		return nil, fmt.Errorf("failed to list ssh keys of github user '%s': invalid login", login)
	}
	opts := &github.ListOptions{PerPage: 100}
	var keys []domain.SSHKey
	for key, err := range c.gh.Users.ListKeysIter(ctx, login, opts) {
		if err != nil {
			return nil, fmt.Errorf("failed to list ssh authentication keys of github user '%s': %w", login, err)
		}
		keys = append(keys, domain.SSHKey{
			ID:    key.GetID(),
			Kind:  domain.KeyKindAuthentication,
			Title: key.GetTitle(),
			Key:   key.GetKey(),
		})
	}
	opts = &github.ListOptions{PerPage: 100}
	for key, err := range c.gh.Users.ListSSHSigningKeysIter(ctx, login, opts) {
		if err != nil {
			return nil, fmt.Errorf("failed to list ssh signing keys of github user '%s': %w", login, err)
		}
		keys = append(keys, domain.SSHKey{
			ID:    key.GetID(),
			Kind:  domain.KeyKindSigning,
			Title: key.GetTitle(),
			Key:   key.GetKey(),
		})
	}
	return keys, nil
}
