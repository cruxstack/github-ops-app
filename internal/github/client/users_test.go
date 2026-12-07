package client

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/cruxstack/github-ops-app/internal/domain"
)

func TestGetUserName(t *testing.T) {
	f := newFakeGitHub(t)
	f.json("GET /users/alice", http.StatusOK, map[string]any{"login": "alice", "name": "Alice Smith"})
	f.json("GET /users/nobody", http.StatusOK, map[string]any{"login": "nobody"})
	c := f.client(t, 1)

	if name, err := c.GetUserName(context.Background(), "alice"); err != nil || name != "Alice Smith" {
		t.Errorf("GetUserName(alice) = %q, %v", name, err)
	}
	if name, err := c.GetUserName(context.Background(), "nobody"); err != nil || name != "" {
		t.Errorf("GetUserName(nobody) = %q, %v; want no name", name, err)
	}
	if _, err := c.GetUserName(context.Background(), "../orgs/acme"); err == nil {
		t.Error("GetUserName accepted a login that changes the request path")
	}
}

func TestListUserSSHKeys(t *testing.T) {
	f := newFakeGitHub(t)
	f.handle("GET /users/alice/keys", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "" {
			nextLink(w, r, "page=2")
			writeJSON(w, http.StatusOK, []map[string]any{{"id": 1, "key": "ssh-ed25519 AAAA1"}})
			return
		}
		writeJSON(w, http.StatusOK, []map[string]any{{"id": 2, "key": "ssh-rsa AAAA2"}})
	})
	f.json("GET /users/alice/ssh_signing_keys", http.StatusOK, []map[string]any{{"id": 3, "key": "ssh-ed25519 AAAA3", "title": "laptop"}})
	c := f.client(t, 1)

	keys, err := c.ListUserSSHKeys(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	want := []domain.SSHKey{
		{ID: 1, Kind: domain.KeyKindAuthentication, Key: "ssh-ed25519 AAAA1"},
		{ID: 2, Kind: domain.KeyKindAuthentication, Key: "ssh-rsa AAAA2"},
		{ID: 3, Kind: domain.KeyKindSigning, Title: "laptop", Key: "ssh-ed25519 AAAA3"},
	}
	if fmt.Sprint(keys) != fmt.Sprint(want) {
		t.Errorf("keys = %+v, want %+v across both pages and kinds", keys, want)
	}

	f.json("GET /users/bob/keys", http.StatusOK, []any{})
	f.json("GET /users/bob/ssh_signing_keys", http.StatusInternalServerError, map[string]any{"message": "boom"})
	if _, err := c.ListUserSSHKeys(context.Background(), "bob"); err == nil || !strings.Contains(err.Error(), "signing keys") {
		t.Errorf("error = %v, want the failed signing key list", err)
	}
	if _, err := c.ListUserSSHKeys(context.Background(), "a/b"); err == nil {
		t.Error("ListUserSSHKeys accepted an invalid login")
	}
}
