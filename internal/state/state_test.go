package state

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"

	"github.com/cruxstack/github-ops-app/internal/domain"
)

func roundTrip(t *testing.T, s domain.StateStore) {
	t.Helper()
	ctx := context.Background()
	if v, err := s.Get(ctx, "missing"); err != nil || v != nil {
		t.Fatalf("Get(missing) = %q, %v; want nil, nil", v, err)
	}
	if err := s.Put(ctx, "okta-sync", []byte(`{"a":1}`)); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(ctx, "okta-sync", []byte(`{"a":2}`)); err != nil {
		t.Fatal(err)
	}
	if v, err := s.Get(ctx, "okta-sync"); err != nil || string(v) != `{"a":2}` {
		t.Fatalf("Get = %q, %v", v, err)
	}
}

func TestMemory(t *testing.T) {
	roundTrip(t, NewMemory())
}

func TestFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "state.json")
	roundTrip(t, NewFile(path))

	// a new store reads what the first one wrote
	if v, err := NewFile(path).Get(context.Background(), "okta-sync"); err != nil || string(v) != `{"a":2}` {
		t.Fatalf("reopened Get = %q, %v", v, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		t.Errorf("state file mode %v is readable by others", perm)
	}
}

func TestFile_Corrupt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(path, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewFile(path).Get(context.Background(), "k"); err == nil {
		t.Error("corrupt file read without error")
	}
}

type fakeSSM struct {
	mu     sync.Mutex
	params map[string]string
	err    error
}

func (f *fakeSSM) GetParameter(_ context.Context, in *ssm.GetParameterInput, _ ...func(*ssm.Options)) (*ssm.GetParameterOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	v, ok := f.params[aws.ToString(in.Name)]
	if !ok {
		return nil, &ssmtypes.ParameterNotFound{}
	}
	return &ssm.GetParameterOutput{Parameter: &ssmtypes.Parameter{Value: aws.String(v)}}, nil
}

func (f *fakeSSM) PutParameter(_ context.Context, in *ssm.PutParameterInput, _ ...func(*ssm.Options)) (*ssm.PutParameterOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if in.Type != ssmtypes.ParameterTypeString || !aws.ToBool(in.Overwrite) {
		return nil, errors.New("unexpected put parameter input")
	}
	if f.params == nil {
		f.params = map[string]string{}
	}
	f.params[aws.ToString(in.Name)] = aws.ToString(in.Value)
	return &ssm.PutParameterOutput{}, nil
}

func TestSSM(t *testing.T) {
	client := &fakeSSM{}
	s, err := NewSSM(context.Background(), "/ops/state/", client)
	if err != nil {
		t.Fatal(err)
	}
	roundTrip(t, s)
	if _, ok := client.params["/ops/state/okta-sync"]; !ok {
		t.Errorf("parameters = %v, want /ops/state/okta-sync", client.params)
	}

	client.err = errors.New("access denied")
	if _, err := s.Get(context.Background(), "okta-sync"); err == nil {
		t.Error("read error was not returned")
	}
}

func TestNewSSM_Prefix(t *testing.T) {
	for _, prefix := range []string{"", "ops/state/", "/ops/state"} {
		if _, err := NewSSM(context.Background(), prefix, &fakeSSM{}); err == nil {
			t.Errorf("prefix %q accepted", prefix)
		}
	}
}
