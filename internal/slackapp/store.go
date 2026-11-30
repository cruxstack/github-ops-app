package slackapp

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"
	"github.com/joho/godotenv"
)

// The names the credentials are saved under, which are also the variables
// the application reads them from.
const (
	EnvToken         = "APP_SLACK_TOKEN"
	EnvSigningSecret = "APP_SLACK_SIGNING_SECRET"
	EnvClientID      = "APP_SLACK_CLIENT_ID"
	EnvClientSecret  = "APP_SLACK_CLIENT_SECRET"
	// EnvTeam is the workspace the app is installed in, as "id|name". It
	// is not secret.
	EnvTeam = "APP_SLACK_TEAM"
)

// Store reads and writes the Slack app's credentials.
type Store interface {
	// Get returns the saved value of a credential, or "".
	Get(ctx context.Context, name string) (string, error)
	// Save saves credentials, replacing saved values.
	Save(ctx context.Context, values map[string]string) error
}

// SSMClient is the part of the SSM API the SSM store uses.
type SSMClient interface {
	GetParameter(ctx context.Context, in *ssm.GetParameterInput, opts ...func(*ssm.Options)) (*ssm.GetParameterOutput, error)
	PutParameter(ctx context.Context, in *ssm.PutParameterInput, opts ...func(*ssm.Options)) (*ssm.PutParameterOutput, error)
}

// SSMStore keeps each credential in a parameter named prefix + name, as
// SecureStrings, except the team, which isn't secret.
type SSMStore struct {
	client   SSMClient
	prefix   string
	kmsKeyID string
}

var _ Store = (*SSMStore)(nil)

// NewSSMStore creates a store under prefix. kmsKeyID encrypts the
// parameters; empty uses the aws/ssm key. A nil client is created from the
// default AWS configuration, which makes no network calls.
func NewSSMStore(ctx context.Context, prefix, kmsKeyID string, client SSMClient) (*SSMStore, error) {
	if prefix == "" {
		return nil, errors.New("ssm parameter prefix is required")
	}
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	if client == nil {
		cfg, err := awsconfig.LoadDefaultConfig(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to load aws configuration: %w", err)
		}
		client = ssm.NewFromConfig(cfg)
	}
	return &SSMStore{client: client, prefix: prefix, kmsKeyID: kmsKeyID}, nil
}

// Get returns a credential's value, or "" if its parameter doesn't exist.
func (s *SSMStore) Get(ctx context.Context, name string) (string, error) {
	param := s.prefix + name
	out, err := s.client.GetParameter(ctx, &ssm.GetParameterInput{Name: aws.String(param), WithDecryption: aws.Bool(true)})
	if err != nil {
		var notFound *ssmtypes.ParameterNotFound
		if errors.As(err, &notFound) {
			return "", nil
		}
		return "", fmt.Errorf("failed to read parameter '%s': %w", param, err)
	}
	if out.Parameter == nil {
		return "", nil
	}
	return aws.ToString(out.Parameter.Value), nil
}

// Save writes each credential to its parameter.
func (s *SSMStore) Save(ctx context.Context, values map[string]string) error {
	for _, name := range slices.Sorted(maps.Keys(values)) {
		param := s.prefix + name
		in := &ssm.PutParameterInput{
			Name:      aws.String(param),
			Value:     aws.String(values[name]),
			Type:      ssmtypes.ParameterTypeSecureString,
			Overwrite: aws.Bool(true),
		}
		if name == EnvTeam {
			in.Type = ssmtypes.ParameterTypeString
		} else if s.kmsKeyID != "" {
			in.KeyId = aws.String(s.kmsKeyID)
		}
		if _, err := s.client.PutParameter(ctx, in); err != nil {
			return fmt.Errorf("failed to write parameter '%s': %w", param, err)
		}
	}
	return nil
}

// EnvFileStore keeps credentials in an env file, the one the GitHub App
// installer writes. Saving replaces the lines of the saved names and keeps
// every other line as it is.
type EnvFileStore struct {
	path string
	mu   sync.Mutex
}

var _ Store = (*EnvFileStore)(nil)

// NewEnvFileStore creates a store that keeps credentials in the env file at
// path.
func NewEnvFileStore(path string) *EnvFileStore {
	return &EnvFileStore{path: path}
}

// Get returns a credential's value, or "" if the file or name is missing.
func (s *EnvFileStore) Get(_ context.Context, name string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	values, err := godotenv.Read(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("failed to read env file '%s': %w", s.path, err)
	}
	return values[name], nil
}

// Save writes credentials to the env file.
func (s *EnvFileStore) Save(_ context.Context, values map[string]string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	var lines []string
	f, err := os.Open(s.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return fmt.Errorf("failed to read env file '%s': %w", s.path, err)
	default:
		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 0, 64<<10), 1<<20)
		for scanner.Scan() {
			lines = append(lines, scanner.Text())
		}
		_ = f.Close()
		if err := scanner.Err(); err != nil {
			return fmt.Errorf("failed to read env file '%s': %w", s.path, err)
		}
	}

	written := make(map[string]bool)
	for i, line := range lines {
		key, _, ok := strings.Cut(strings.TrimSpace(line), "=")
		key = strings.TrimSpace(strings.TrimPrefix(key, "export "))
		if _, saving := values[key]; ok && saving {
			if lines[i], err = envLine(key, values[key]); err != nil {
				return err
			}
			written[key] = true
		}
	}
	for _, key := range slices.Sorted(maps.Keys(values)) {
		if !written[key] {
			line, err := envLine(key, values[key])
			if err != nil {
				return err
			}
			lines = append(lines, line)
		}
	}

	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("failed to create directory '%s': %w", dir, err)
	}
	content := strings.Join(lines, "\n") + "\n"
	if err := os.WriteFile(s.path, []byte(content), 0o600); err != nil {
		return fmt.Errorf("failed to write env file '%s': %w", s.path, err)
	}
	return nil
}

// envLine formats one line the way godotenv reads it back.
func envLine(key, value string) (string, error) {
	line, err := godotenv.Marshal(map[string]string{key: value})
	if err != nil {
		return "", fmt.Errorf("failed to format %s for the env file: %w", key, err)
	}
	return line, nil
}
