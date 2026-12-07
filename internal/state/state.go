// Package state keeps small records that must outlive a run, such as what
// each report last posted and when, in memory, in a file, or in AWS SSM
// Parameter Store.
package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"

	"github.com/cruxstack/github-ops-app/internal/domain"
)

// Memory keeps records in memory, so they are lost when the process exits.
type Memory struct {
	mu      sync.Mutex
	records map[string][]byte
}

var _ domain.StateStore = (*Memory)(nil)

// NewMemory creates an empty Memory store.
func NewMemory() *Memory {
	return &Memory{records: make(map[string][]byte)}
}

// Get returns the record stored under key, or nil.
func (m *Memory) Get(_ context.Context, key string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.records[key]), nil
}

// Put stores a record under key.
func (m *Memory) Put(_ context.Context, key string, value []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.records[key] = slices.Clone(value)
	return nil
}

// File keeps records in one JSON file. Writes replace the file atomically.
// It is for a single process; separate processes sharing the file can lose
// each other's writes.
type File struct {
	path string
	mu   sync.Mutex
}

var _ domain.StateStore = (*File)(nil)

// NewFile creates a store that keeps records in the file at path. The file
// and its directory are created on the first write.
func NewFile(path string) *File {
	return &File{path: path}
}

func (f *File) read() (map[string]string, error) {
	b, err := os.ReadFile(f.path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read state file '%s': %w", f.path, err)
	}
	records := map[string]string{}
	if err := json.Unmarshal(b, &records); err != nil {
		return nil, fmt.Errorf("failed to parse state file '%s': %w", f.path, err)
	}
	return records, nil
}

// Get returns the record stored under key, or nil.
func (f *File) Get(_ context.Context, key string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	records, err := f.read()
	if err != nil {
		return nil, err
	}
	v, ok := records[key]
	if !ok {
		return nil, nil
	}
	return []byte(v), nil
}

// Put stores a record under key.
func (f *File) Put(_ context.Context, key string, value []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	records, err := f.read()
	if err != nil {
		return err
	}
	records[key] = string(value)

	b, err := json.MarshalIndent(records, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to encode state file '%s': %w", f.path, err)
	}
	dir := filepath.Dir(f.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("failed to create state directory '%s': %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".state-*")
	if err != nil {
		return fmt.Errorf("failed to write state file '%s': %w", f.path, err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("failed to write state file '%s': %w", f.path, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("failed to write state file '%s': %w", f.path, err)
	}
	if err := os.Rename(tmp.Name(), f.path); err != nil {
		return fmt.Errorf("failed to write state file '%s': %w", f.path, err)
	}
	return nil
}

// SSMClient is the part of the SSM API the SSM store uses.
type SSMClient interface {
	GetParameter(ctx context.Context, in *ssm.GetParameterInput, opts ...func(*ssm.Options)) (*ssm.GetParameterOutput, error)
	PutParameter(ctx context.Context, in *ssm.PutParameterInput, opts ...func(*ssm.Options)) (*ssm.PutParameterOutput, error)
}

// SSM keeps each record in a String parameter named prefix + key. Records
// are not secret, so they are not encrypted. Parameters use intelligent
// tiering, so a record over 4 KB is kept as an advanced parameter.
type SSM struct {
	client SSMClient
	prefix string
}

var _ domain.StateStore = (*SSM)(nil)

// NewSSM creates a store that keeps records under prefix, a path that
// starts and ends with a slash, such as /github-ops-app/state/. A nil client
// is created from the default AWS configuration, which makes no network
// calls.
func NewSSM(ctx context.Context, prefix string, client SSMClient) (*SSM, error) {
	if !strings.HasPrefix(prefix, "/") || !strings.HasSuffix(prefix, "/") {
		return nil, fmt.Errorf("state parameter prefix '%s' must start and end with a slash", prefix)
	}
	if client == nil {
		cfg, err := awsconfig.LoadDefaultConfig(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to load aws configuration: %w", err)
		}
		client = ssm.NewFromConfig(cfg)
	}
	return &SSM{client: client, prefix: prefix}, nil
}

// Get returns the record stored under key, or nil.
func (s *SSM) Get(ctx context.Context, key string) ([]byte, error) {
	name := s.prefix + key
	out, err := s.client.GetParameter(ctx, &ssm.GetParameterInput{Name: aws.String(name)})
	if err != nil {
		var notFound *ssmtypes.ParameterNotFound
		if errors.As(err, &notFound) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to read state parameter '%s': %w", name, err)
	}
	if out.Parameter == nil || out.Parameter.Value == nil {
		return nil, nil
	}
	return []byte(*out.Parameter.Value), nil
}

// Put stores a record under key.
func (s *SSM) Put(ctx context.Context, key string, value []byte) error {
	name := s.prefix + key
	_, err := s.client.PutParameter(ctx, &ssm.PutParameterInput{
		Name:      aws.String(name),
		Value:     aws.String(string(value)),
		Type:      ssmtypes.ParameterTypeString,
		Overwrite: aws.Bool(true),
		// a standard parameter holds 4 KB; a larger record, such as the
		// notices sent to hundreds of members, becomes an advanced one
		Tier: ssmtypes.ParameterTierIntelligentTiering,
	})
	if err != nil {
		return fmt.Errorf("failed to write state parameter '%s': %w", name, err)
	}
	return nil
}
