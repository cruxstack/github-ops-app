package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"

	"github.com/cruxstack/github-ops-app/internal/domain"
)

const testPEM = "-----BEGIN RSA PRIVATE KEY-----\nMIIB\n-----END RSA PRIVATE KEY-----"

// baseEnv is the smallest valid configuration.
func baseEnv() map[string]string {
	return map[string]string{
		"APP_GITHUB_ORG":             "acme",
		"APP_GITHUB_APP_ID":          "123",
		"APP_GITHUB_APP_PRIVATE_KEY": testPEM,
		"APP_GITHUB_WEBHOOK_SECRET":  "whsec",
	}
}

func envOf(m map[string]string) Env {
	return Env{Lookup: func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}}
}

func load(t *testing.T, m map[string]string) (*Config, error) {
	t.Helper()
	return Load(context.Background(), envOf(m))
}

func with(overrides map[string]string) map[string]string {
	m := baseEnv()
	for k, v := range overrides {
		if v == "<unset>" {
			delete(m, k)
			continue
		}
		m[k] = v
	}
	return m
}

func TestLoad_Defaults(t *testing.T) {
	cfg, err := load(t, baseEnv())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LogLevel != slog.LevelInfo || cfg.Server.ListenAddr != ":8080" || cfg.Server.BasePath != "" {
		t.Errorf("bootstrap = %+v", cfg.Bootstrap)
	}
	if cfg.GitHub.WebURL != "https://github.com" || cfg.GitHub.InstallationID != 0 || string(cfg.GitHub.PrivateKey) != testPEM {
		t.Errorf("github = %+v", cfg.GitHub)
	}
	if cfg.PRCompliance.Enabled || strings.Join(cfg.PRCompliance.MonitoredBranches, ",") != "main,master" {
		t.Errorf("pr compliance = %+v", cfg.PRCompliance)
	}
	if cfg.Okta.Enabled || cfg.Slack.Enabled || cfg.SecurityAlerts.Enabled || cfg.Installer.Enabled {
		t.Error("optional feature enabled by default")
	}
	if cfg.SecurityAlerts.MinAgeDays != 30 || cfg.SecurityAlerts.MinSeverity != "high" || cfg.SecurityAlerts.IncludeArchivedRepos {
		t.Errorf("security alerts = %+v", cfg.SecurityAlerts)
	}
}

func TestLoad_AllFeatures(t *testing.T) {
	rules := `[{"name":"eng","okta_group_pattern":"^eng-","github_team_prefix":"eng-","create_team_if_missing":true,"team_privacy":"secret"}]`
	cfg, err := load(t, with(map[string]string{
		"APP_LOG_LEVEL":                              "debug",
		"APP_LISTEN_ADDR":                            "127.0.0.1:9000",
		"APP_BASE_PATH":                              "prod/",
		"APP_PUBLIC_URL":                             "https://ops.example.com/prod/",
		"APP_ADMIN_TOKEN":                            "0123456789abcdef",
		"APP_GITHUB_INSTALLATION_ID":                 "456",
		"APP_GITHUB_BASE_URL":                        "https://ghe.example.com/api/v3/",
		"APP_PR_COMPLIANCE_ENABLED":                  "true",
		"APP_PR_MONITORED_BRANCHES":                  "main, release/* ,",
		"APP_OKTA_DOMAIN":                            "acme.okta.com",
		"APP_OKTA_CLIENT_ID":                         "client",
		"APP_OKTA_PRIVATE_KEY":                       strings.ReplaceAll(testPEM, "\n", `\n`),
		"APP_OKTA_SYNC_RULES":                        rules,
		"APP_OKTA_SYNC_SAFETY_THRESHOLD":             "0.25",
		"APP_OKTA_ORPHANED_USER_NOTIFICATIONS":       "false",
		"APP_SECURITY_ALERTS_ENABLED":                "1",
		"APP_SECURITY_ALERTS_MIN_AGE_DAYS":           "7",
		"APP_SECURITY_ALERTS_MIN_SEVERITY":           "CRITICAL",
		"APP_SECURITY_ALERTS_INCLUDE_ARCHIVED_REPOS": "true",
		"APP_SLACK_TOKEN":                            "xoxb-1",
		"APP_SLACK_CHANNEL":                          "C1",
		"APP_SLACK_API_URL":                          "https://slack.test/api",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LogLevel != slog.LevelDebug || cfg.Server.BasePath != "/prod" || cfg.Server.PublicURL != "https://ops.example.com/prod" {
		t.Errorf("bootstrap = %+v", cfg.Bootstrap)
	}
	if cfg.GitHub.InstallationID != 456 || cfg.GitHub.WebURL != "https://ghe.example.com" {
		t.Errorf("github = %+v", cfg.GitHub)
	}
	if !cfg.Okta.Enabled || cfg.Okta.SyncSafetyThreshold != 0.25 || cfg.Okta.OrphanedUserNotifications ||
		cfg.Okta.GitHubUserField != "githubUsername" || string(cfg.Okta.PrivateKey) != testPEM {
		t.Errorf("okta = %+v", cfg.Okta)
	}
	if len(cfg.Okta.SyncRules) != 1 || !cfg.Okta.SyncRules[0].CreateTeamIfMissing {
		t.Errorf("rules = %+v", cfg.Okta.SyncRules)
	}
	if cfg.SecurityAlerts.MinAgeDays != 7 || cfg.SecurityAlerts.MinSeverity != "critical" || !cfg.SecurityAlerts.IncludeArchivedRepos {
		t.Errorf("security alerts = %+v", cfg.SecurityAlerts)
	}
	if !cfg.Slack.Enabled || cfg.Slack.APIURL != "https://slack.test/api/" {
		t.Errorf("slack = %+v", cfg.Slack)
	}
	for branch, want := range map[string]bool{"main": true, "refs/heads/release/1.2": true, "release/1/2": false, "dev": false} {
		if got := cfg.ShouldMonitorBranch(branch); got != want {
			t.Errorf("ShouldMonitorBranch(%q) = %v, want %v", branch, got, want)
		}
	}
}

func TestLoad_Errors(t *testing.T) {
	okta := map[string]string{
		"APP_OKTA_DOMAIN":      "acme.okta.com",
		"APP_OKTA_CLIENT_ID":   "client",
		"APP_OKTA_PRIVATE_KEY": testPEM,
		"APP_OKTA_SYNC_RULES":  `[{"okta_group_name":"eng"}]`,
	}
	withOkta := func(overrides map[string]string) map[string]string {
		m := with(okta)
		for k, v := range overrides {
			if v == "<unset>" {
				delete(m, k)
			} else {
				m[k] = v
			}
		}
		return m
	}

	tests := []struct {
		name string
		env  map[string]string
		want string
	}{
		{"missing org", with(map[string]string{"APP_GITHUB_ORG": "<unset>"}), "APP_GITHUB_ORG is required"},
		{"bad org", with(map[string]string{"APP_GITHUB_ORG": "acme/x"}), "not a valid organization"},
		{"empty app id", with(map[string]string{"APP_GITHUB_APP_ID": ""}), "APP_GITHUB_APP_ID is required"},
		{"bad app id", with(map[string]string{"APP_GITHUB_APP_ID": "abc"}), "not a positive integer"},
		{"missing key", with(map[string]string{"APP_GITHUB_APP_PRIVATE_KEY": "<unset>"}), "APP_GITHUB_APP_PRIVATE_KEY or"},
		{"key and path", with(map[string]string{"APP_GITHUB_APP_PRIVATE_KEY_PATH": "/k.pem"}), "mutually exclusive"},
		{"missing webhook secret", with(map[string]string{"APP_GITHUB_WEBHOOK_SECRET": "<unset>"}), "APP_GITHUB_WEBHOOK_SECRET is required"},
		{"bad base url", with(map[string]string{"APP_GITHUB_BASE_URL": "ghe.example.com"}), "not an http(s) url"},
		{"short admin token", with(map[string]string{"APP_ADMIN_TOKEN": "short"}), "at least 16"},
		{"bad bool", with(map[string]string{"APP_PR_COMPLIANCE_ENABLED": "yes please"}), "not a boolean"},
		{"bad branch glob", with(map[string]string{"APP_PR_MONITORED_BRANCHES": "release/["}), "invalid pattern"},
		{"bad log level", with(map[string]string{"APP_LOG_LEVEL": "loud"}), "APP_LOG_LEVEL"},
		{"bad listen addr", with(map[string]string{"APP_LISTEN_ADDR": "8080"}), "APP_LISTEN_ADDR"},
		{"bad base path", with(map[string]string{"APP_BASE_PATH": "/a b"}), "APP_BASE_PATH"},
		{"removed debug var", with(map[string]string{"APP_DEBUG_ENABLED": "true"}), "APP_LOG_LEVEL=debug"},
		{"removed port var", with(map[string]string{"APP_PORT": "8080"}), "APP_LISTEN_ADDR"},
		{"removed okta key var", with(map[string]string{"APP_OKTA_KEY_ID": "kid"}), "APP_OKTA_PRIVATE_KEY_ID"},
		{"partial okta", with(map[string]string{"APP_OKTA_DOMAIN": "acme.okta.com"}), "APP_OKTA_CLIENT_ID is required"},
		{"okta domain with scheme", withOkta(map[string]string{"APP_OKTA_DOMAIN": "https://acme.okta.com"}), "must be a host name"},
		{"okta rules missing", withOkta(map[string]string{"APP_OKTA_SYNC_RULES": "<unset>"}), "APP_OKTA_SYNC_RULES is required"},
		{"okta rules not json", withOkta(map[string]string{"APP_OKTA_SYNC_RULES": "{"}), "APP_OKTA_SYNC_RULES"},
		{"okta rules empty", withOkta(map[string]string{"APP_OKTA_SYNC_RULES": "[]"}), "no rules"},
		{"okta rule typo", withOkta(map[string]string{"APP_OKTA_SYNC_RULES": `[{"okta_group":"eng"}]`}), "unknown field"},
		{"okta rule invalid", withOkta(map[string]string{"APP_OKTA_SYNC_RULES": `[{"okta_group_pattern":"("}]`}), "rule 0"},
		{"okta threshold", withOkta(map[string]string{"APP_OKTA_SYNC_SAFETY_THRESHOLD": "1.5"}), "from 0 to 1"},
		{"alert age", with(map[string]string{"APP_SECURITY_ALERTS_MIN_AGE_DAYS": "-1"}), "non-negative"},
		{"alert severity", with(map[string]string{"APP_SECURITY_ALERTS_MIN_SEVERITY": "urgent"}), "not one of"},
		{"slack token only", with(map[string]string{"APP_SLACK_TOKEN": "xoxb"}), "APP_SLACK_CHANNEL is required"},
		{"slack channel only", with(map[string]string{"APP_SLACK_CHANNEL": "C1"}), "APP_SLACK_TOKEN is required"},
		{"installer files mode", with(map[string]string{"GITHUB_APP_INSTALLER_ENABLED": "true", "STORAGE_MODE": "files"}), "not supported"},
		{"installer ssm without prefix", with(map[string]string{"GITHUB_APP_INSTALLER_ENABLED": "true", "STORAGE_MODE": "aws-ssm"}), "AWS_SSM_PARAMETER_PREFIX"},
		{"installer envfile in lambda", with(map[string]string{"GITHUB_APP_INSTALLER_ENABLED": "true", "AWS_LAMBDA_FUNCTION_NAME": "fn"}), "does not persist in lambda"},
		{"slack setup ssm without prefix", with(map[string]string{"APP_SLACK_SETUP_ENABLED": "true", "STORAGE_MODE": "aws-ssm"}), "AWS_SSM_PARAMETER_PREFIX"},
		{"slack setup envfile in lambda", with(map[string]string{"APP_SLACK_SETUP_ENABLED": "true", "AWS_LAMBDA_FUNCTION_NAME": "fn"}), "does not persist in lambda"},
		{"slack command", with(map[string]string{"APP_SLACK_COMMAND": "github-ops"}), "APP_SLACK_COMMAND"},
		{"slack app name", with(map[string]string{"APP_SLACK_APP_NAME": strings.Repeat("x", 36)}), "35 characters"},
		{"slack signing secret alone", with(map[string]string{"APP_SLACK_SIGNING_SECRET": "s"}), "APP_SLACK_SIGNING_SECRET requires"},
		{"slack allowed users alone", with(map[string]string{"APP_SLACK_TOKEN": "xoxb", "APP_SLACK_CHANNEL": "C1", "APP_SLACK_COMMAND_ALLOWED_USERS": "U1AB"}), "requires APP_SLACK_SIGNING_SECRET"},
		{"slack allowed user id", with(map[string]string{"APP_SLACK_COMMAND_ALLOWED_USERS": "@alice"}), "not a slack user id"},
		{"report repeat", with(map[string]string{"APP_REPORT_REPEAT": "hourly"}), "APP_REPORT_REPEAT"},
		{"report time without daily", with(map[string]string{"APP_REPORT_DAILY_TIME": "08:00"}), "requires APP_REPORT_REPEAT=daily"},
		{"report zone without daily", with(map[string]string{"APP_REPORT_TIMEZONE": "UTC"}), "requires APP_REPORT_REPEAT=daily"},
		{"state without daily", with(map[string]string{"APP_STATE_FILE": "state.json"}), "requires APP_REPORT_REPEAT=daily"},
		{"report time", with(map[string]string{"APP_REPORT_REPEAT": "daily", "APP_REPORT_DAILY_TIME": "9am"}), "24-hour time"},
		{"report zone", with(map[string]string{"APP_REPORT_REPEAT": "daily", "APP_REPORT_TIMEZONE": "Mars/Olympus"}), "not a time zone"},
		{"state prefix", with(map[string]string{"APP_REPORT_REPEAT": "daily", "APP_STATE_SSM_PREFIX": "/ops/state"}), "start and end with a slash"},
		{"state both", with(map[string]string{"APP_REPORT_REPEAT": "daily", "APP_STATE_SSM_PREFIX": "/s/", "APP_STATE_FILE": "s.json"}), "mutually exclusive"},
		{"state file in lambda", with(map[string]string{"APP_REPORT_REPEAT": "daily", "APP_STATE_FILE": "s.json", "AWS_LAMBDA_FUNCTION_NAME": "fn"}), "does not persist in lambda"},
		{"no state in lambda", with(map[string]string{"APP_REPORT_REPEAT": "daily", "AWS_LAMBDA_FUNCTION_NAME": "fn"}), "APP_STATE_SSM_PREFIX is required in lambda"},
		{"member policy without okta", with(map[string]string{"APP_MEMBER_POLICY_NAME": "present"}), "require okta sync"},
		{"unknown key type", withOkta(map[string]string{"APP_MEMBER_POLICY_PROHIBITED_KEY_TYPES": "ed25519,ssh-rsa"}), `unknown key type "ssh-rsa"`},
		{"unsized key type", withOkta(map[string]string{"APP_MEMBER_POLICY_PROHIBITED_KEY_TYPES": "ed25519-256"}), "have no size"},
		{"empty key types", withOkta(map[string]string{"APP_MEMBER_POLICY_PROHIBITED_KEY_TYPES": " , "}), "list is empty"},
		{"name requirement", withOkta(map[string]string{"APP_MEMBER_POLICY_NAME": "first-name"}), "APP_MEMBER_POLICY_NAME"},
		{"enforce without a policy", withOkta(map[string]string{"APP_MEMBER_POLICY_ENFORCE": "false"}), "APP_MEMBER_POLICY_ENFORCE requires"},
		{"policy footer without a policy", withOkta(map[string]string{"APP_SLACK_FOOTER_NOTE_MEMBER_POLICY": "help"}), "APP_SLACK_FOOTER_NOTE_MEMBER_POLICY requires"},
		{"notify members without slack", withOkta(map[string]string{"APP_MEMBER_POLICY_NAME": "present", "APP_MEMBER_POLICY_NOTIFY_MEMBERS": "true"}), "requires APP_SLACK_TOKEN"},
		{"member notices in lambda without state", withOkta(map[string]string{
			"APP_MEMBER_POLICY_NAME": "present", "APP_SLACK_TOKEN": "xoxb", "APP_SLACK_CHANNEL": "C1", "AWS_LAMBDA_FUNCTION_NAME": "fn",
		}), "APP_STATE_SSM_PREFIX is required in lambda when the member policy notifies members"},
		{"name grace in lambda without state", withOkta(map[string]string{
			"APP_MEMBER_POLICY_NAME": "present", "APP_MEMBER_POLICY_NAME_GRACE_DAYS": "7", "AWS_LAMBDA_FUNCTION_NAME": "fn",
		}), "APP_STATE_SSM_PREFIX is required in lambda when the member policy has a name grace period"},
		{"name grace days", withOkta(map[string]string{"APP_MEMBER_POLICY_NAME": "present", "APP_MEMBER_POLICY_NAME_GRACE_DAYS": "a week"}), "not a non-negative integer"},
		{"name grace without a name requirement", withOkta(map[string]string{"APP_MEMBER_POLICY_PROHIBITED_KEY_TYPES": "dsa", "APP_MEMBER_POLICY_NAME_GRACE_DAYS": "0"}), "APP_MEMBER_POLICY_NAME_GRACE_DAYS requires APP_MEMBER_POLICY_NAME"},
		{"name grace without enforcement", withOkta(map[string]string{
			"APP_MEMBER_POLICY_NAME": "present", "APP_MEMBER_POLICY_ENFORCE": "false", "APP_MEMBER_POLICY_NAME_GRACE_DAYS": "7",
		}), "APP_MEMBER_POLICY_NAME_GRACE_DAYS requires APP_MEMBER_POLICY_ENFORCE=true"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := load(t, tt.env)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestLoad_SlackCommands(t *testing.T) {
	cfg, err := load(t, with(map[string]string{
		"APP_SLACK_TOKEN":                 "xoxb-1",
		"APP_SLACK_CHANNEL":               "C1",
		"APP_SLACK_SIGNING_SECRET":        "signing",
		"APP_SLACK_COMMAND_ALLOWED_USERS": "U0123ABCD, W0123ABCD",
		"APP_SLACK_COMMAND":               "/ops",
		"APP_SLACK_APP_NAME":              "Ops",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Slack.CommandsEnabled() || cfg.Slack.Pending || strings.Join(cfg.Slack.CommandAllowedUsers, ",") != "U0123ABCD,W0123ABCD" {
		t.Errorf("slack = %+v", cfg.Slack)
	}
	if cfg.SlackApp.Command != "/ops" || cfg.SlackApp.Name != "Ops" || cfg.SlackApp.SetupEnabled {
		t.Errorf("slack app = %+v", cfg.SlackApp)
	}

	cfg, err = load(t, baseEnv())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Slack.CommandsEnabled() || cfg.SlackApp.Command != DefaultSlackCommand || cfg.SlackApp.Name != DefaultSlackAppName {
		t.Errorf("defaults: slack = %+v, slack app = %+v", cfg.Slack, cfg.SlackApp)
	}
}

func TestLoad_SlackSetupPending(t *testing.T) {
	tokenARN := "arn:aws:ssm:us-east-1:123456789012:parameter/ops/APP_SLACK_TOKEN"
	secretARN := "arn:aws:ssm:us-east-1:123456789012:parameter/ops/APP_SLACK_SIGNING_SECRET"
	m := with(map[string]string{
		"APP_SLACK_SETUP_ENABLED":  "true",
		"STORAGE_MODE":             "aws-ssm",
		"AWS_SSM_PARAMETER_PREFIX": "/ops/",
		"APP_SLACK_TOKEN":          tokenARN,
		"APP_SLACK_SIGNING_SECRET": secretARN,
		"APP_SLACK_CHANNEL":        "C1",
	})
	saved := map[string]string{}
	env := envOf(m)
	env.ResolveSSM = func(_ context.Context, arn string) (string, error) {
		if v, ok := saved[arn]; ok {
			return v, nil
		}
		return "", fmt.Errorf("failed to get parameter: %w", &ssmtypes.ParameterNotFound{})
	}

	// before the setup page saves the credentials, slack is pending
	cfg, err := Load(context.Background(), env)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Slack.Enabled || !cfg.Slack.Pending || cfg.Slack.CommandsEnabled() {
		t.Errorf("before setup: slack = %+v", cfg.Slack)
	}
	if cfg.Installer.SSMParameterPrefix != "/ops/" {
		t.Errorf("installer = %+v", cfg.Installer)
	}

	saved[tokenARN], saved[secretARN] = "xoxb-1", "signing"
	cfg, err = Load(context.Background(), env)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Slack.Enabled || cfg.Slack.Pending || !cfg.Slack.CommandsEnabled() {
		t.Errorf("after setup: slack = %+v", cfg.Slack)
	}

	// a channel can be set after the app is installed
	delete(m, "APP_SLACK_CHANNEL")
	if cfg, err = Load(context.Background(), env); err != nil || !cfg.Slack.Pending {
		t.Errorf("without a channel: err = %v, slack = %+v", err, cfg.Slack)
	}

	// other ssm failures are still errors
	env.ResolveSSM = func(context.Context, string) (string, error) { return "", errors.New("access denied") }
	if _, err := Load(context.Background(), env); err == nil || !strings.Contains(err.Error(), "access denied") {
		t.Errorf("error = %v, want the ssm failure", err)
	}

	// without the setup page, a missing parameter is an error
	m["APP_SLACK_SETUP_ENABLED"] = "false"
	env.ResolveSSM = func(context.Context, string) (string, error) {
		return "", fmt.Errorf("failed to get parameter: %w", &ssmtypes.ParameterNotFound{})
	}
	if _, err := Load(context.Background(), env); err == nil {
		t.Error("missing slack token parameter loaded without the setup page")
	}
}

func TestLoad_Reports(t *testing.T) {
	cfg, err := load(t, baseEnv())
	if err != nil {
		t.Fatal(err)
	}
	if r := cfg.Reports; r.Repeat != ReportRepeatEveryRun || r.DailyTime != DefaultReportDailyTime || r.Location != time.UTC {
		t.Errorf("defaults = %+v", r)
	}

	cfg, err = load(t, with(map[string]string{
		"APP_REPORT_REPEAT":        "Daily",
		"APP_REPORT_DAILY_TIME":    "08:30",
		"APP_REPORT_TIMEZONE":      "America/New_York",
		"APP_STATE_SSM_PREFIX":     "/ops/state/",
		"AWS_LAMBDA_FUNCTION_NAME": "fn",
	}))
	if err != nil {
		t.Fatal(err)
	}
	r := cfg.Reports
	if r.Repeat != ReportRepeatDaily || r.DailyTime.String() != "08:30" || r.Location.String() != "America/New_York" || r.StateSSMPrefix != "/ops/state/" {
		t.Errorf("reports = %+v", r)
	}

	// outside lambda, state may be kept in memory
	if _, err := load(t, with(map[string]string{"APP_REPORT_REPEAT": "daily"})); err != nil {
		t.Errorf("daily without a state store: %v", err)
	}
}

func TestLoad_ReportsEveryProblem(t *testing.T) {
	_, err := load(t, map[string]string{"APP_LOG_LEVEL": "loud"})
	if err == nil {
		t.Fatal("empty configuration loaded")
	}
	for _, want := range []string{"APP_LOG_LEVEL", "APP_GITHUB_ORG", "APP_GITHUB_APP_ID", "APP_GITHUB_WEBHOOK_SECRET"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error lacks %s: %v", want, err)
		}
	}
}

func TestLoad_ResolvesSSMParameters(t *testing.T) {
	arn := "arn:aws-us-gov:ssm:us-gov-west-1:123456789012:parameter/ops/webhook"
	m := with(map[string]string{"APP_GITHUB_WEBHOOK_SECRET": arn, "APP_GITHUB_APP_ID": "arn:aws:ssm:us-east-1:1:parameter/ops/app-id"})
	env := envOf(m)
	env.ResolveSSM = func(_ context.Context, got string) (string, error) {
		switch got {
		case arn:
			return "from-ssm", nil
		case m["APP_GITHUB_APP_ID"]:
			return "999", nil
		}
		return "", errors.New("unexpected arn " + got)
	}

	cfg, err := Load(context.Background(), env)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.GitHub.WebhookSecret != "from-ssm" || cfg.GitHub.AppID != 999 {
		t.Errorf("github = %+v", cfg.GitHub)
	}

	env.ResolveSSM = func(context.Context, string) (string, error) { return "", errors.New("access denied") }
	if _, err := Load(context.Background(), env); err == nil || !strings.Contains(err.Error(), "access denied") {
		t.Errorf("error = %v, want the ssm failure", err)
	}
}

func TestLoad_PrivateKeyPath(t *testing.T) {
	file := filepath.Join(t.TempDir(), "key.pem")
	if err := os.WriteFile(file, []byte(testPEM), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := load(t, with(map[string]string{"APP_GITHUB_APP_PRIVATE_KEY": "<unset>", "APP_GITHUB_APP_PRIVATE_KEY_PATH": file}))
	if err != nil {
		t.Fatal(err)
	}
	if string(cfg.GitHub.PrivateKey) != testPEM {
		t.Errorf("private key = %q", cfg.GitHub.PrivateKey)
	}

	_, err = load(t, with(map[string]string{"APP_GITHUB_APP_PRIVATE_KEY": "<unset>", "APP_GITHUB_APP_PRIVATE_KEY_PATH": file + ".missing"}))
	if err == nil {
		t.Error("missing key file loaded")
	}
}

func TestLoadBootstrap_IgnoresAppSettings(t *testing.T) {
	env := map[string]string{
		"GITHUB_APP_INSTALLER_ENABLED": "yes",
		"STORAGE_DIR":                  "/data/.env",
		"APP_GITHUB_ORG":               "acme",
		"APP_GITHUB_BASE_URL":          "https://ghe.example.com/api/v3",
		"APP_GITHUB_APP_ID":            "not checked here",
	}
	b, err := LoadBootstrap(envOf(env))
	if err != nil {
		t.Fatal(err)
	}
	if !b.Installer.Enabled || b.Installer.StorageMode != "envfile" || b.Installer.StorageDir != "/data/.env" ||
		b.Installer.GitHubOrg != "acme" || b.Installer.GitHubURL != "https://ghe.example.com" {
		t.Errorf("installer = %+v", b.Installer)
	}

	delete(env, "APP_GITHUB_ORG")
	if _, err := LoadBootstrap(envOf(env)); err == nil || !strings.Contains(err.Error(), "APP_GITHUB_ORG") {
		t.Errorf("error = %v, want the installer to require the org", err)
	}
}

func TestLoadBootstrap_ResolvesSSMParameters(t *testing.T) {
	env := envOf(map[string]string{
		"GITHUB_APP_INSTALLER_ENABLED": "true",
		"APP_GITHUB_ORG":               "arn:aws:ssm:us-east-1:123456789012:parameter/ops/org",
	})
	env.ResolveSSM = func(context.Context, string) (string, error) { return "acme", nil }
	b, err := LoadBootstrap(env)
	if err != nil {
		t.Fatal(err)
	}
	if b.Installer.GitHubOrg != "acme" {
		t.Errorf("installer org = %q, want the parameter's value", b.Installer.GitHubOrg)
	}
}

func TestWebURLFromAPI(t *testing.T) {
	for api, want := range map[string]string{
		"https://ghe.example.com/api/v3":  "https://ghe.example.com",
		"https://ghe.example.com/api/v3/": "https://ghe.example.com",
		"https://api.github.com":          "https://github.com",
		"https://127.0.0.1:8443":          "https://127.0.0.1:8443",
	} {
		if got := webURLFromAPI(api); got != want {
			t.Errorf("webURLFromAPI(%q) = %q, want %q", api, got, want)
		}
	}
}

func TestLoad_MemberPolicy(t *testing.T) {
	okta := map[string]string{
		"APP_OKTA_DOMAIN":      "acme.okta.com",
		"APP_OKTA_CLIENT_ID":   "client",
		"APP_OKTA_PRIVATE_KEY": testPEM,
		"APP_OKTA_SYNC_RULES":  `[{"okta_group_name":"eng"}]`,
	}
	withOkta := func(overrides map[string]string) map[string]string {
		m := with(okta)
		maps.Copy(m, overrides)
		return m
	}

	cfg, err := load(t, withOkta(nil))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MemberPolicy.Enabled() || cfg.MemberPolicy.NotifyMembers {
		t.Errorf("member policy = %+v, want none by default", cfg.MemberPolicy)
	}

	cfg, err = load(t, withOkta(map[string]string{
		"APP_MEMBER_POLICY_PROHIBITED_KEY_TYPES": "ED25519, rsa-2048",
		"APP_MEMBER_POLICY_NAME":                 "Last-Name",
		"APP_SLACK_TOKEN":                        "xoxb",
		"APP_SLACK_CHANNEL":                      "C1",
		"APP_SLACK_FOOTER_NOTE_MEMBER_POLICY":    "Ask in <#C0HELP>",
		"APP_STATE_FILE":                         "state.json",
	}))
	if err != nil {
		t.Fatal(err)
	}
	p := cfg.MemberPolicy
	want := []domain.KeyRule{{Type: domain.KeyTypeEd25519}, {Type: domain.KeyTypeRSA, MaxBits: 2048}}
	if !slices.Equal(p.ProhibitedKeys, want) || p.Name != domain.NameLastName || !p.Enforce || !p.NotifyMembers {
		t.Errorf("member policy = %+v, want it enforced, with notices", p)
	}
	if cfg.Slack.MemberPolicyFooterNote != "Ask in <#C0HELP>" || cfg.Reports.StateFile != "state.json" {
		t.Errorf("footer %q, state file %q; state is allowed for member notices without daily reports",
			cfg.Slack.MemberPolicyFooterNote, cfg.Reports.StateFile)
	}

	cfg, err = load(t, withOkta(map[string]string{
		"APP_MEMBER_POLICY_NAME":           "present",
		"APP_MEMBER_POLICY_ENFORCE":        "false",
		"APP_MEMBER_POLICY_NOTIFY_MEMBERS": "false",
		"APP_SLACK_TOKEN":                  "xoxb",
		"APP_SLACK_CHANNEL":                "C1",
		"AWS_LAMBDA_FUNCTION_NAME":         "fn",
	}))
	if err != nil {
		t.Fatalf("report-only policy without notices needs no state in lambda: %v", err)
	}
	if cfg.MemberPolicy.Enforce || cfg.MemberPolicy.NotifyMembers {
		t.Errorf("member policy = %+v, want it reported only, without notices", cfg.MemberPolicy)
	}

	// without slack, notices are off unless asked for
	cfg, err = load(t, withOkta(map[string]string{"APP_MEMBER_POLICY_NAME": "off", "APP_MEMBER_POLICY_PROHIBITED_KEY_TYPES": "dsa"}))
	if err != nil || cfg.MemberPolicy.NotifyMembers || cfg.MemberPolicy.Name != "" {
		t.Errorf("member policy = %+v, %v", cfg.MemberPolicy, err)
	}
	raw, _ := json.Marshal(cfg.Redacted())
	if !strings.Contains(string(raw), `"member_policy_prohibited_key_types":["dsa"]`) {
		t.Errorf("redacted config lacks the member policy: %s", raw)
	}

	// a name grace period keeps state, even without notices
	cfg, err = load(t, withOkta(map[string]string{
		"APP_MEMBER_POLICY_NAME":            "last-name",
		"APP_MEMBER_POLICY_NAME_GRACE_DAYS": "14",
		"APP_STATE_SSM_PREFIX":              "/github-ops-app/state/",
		"AWS_LAMBDA_FUNCTION_NAME":          "fn",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if p := cfg.MemberPolicy; p.NameGraceDays != 14 || !p.HasNameGrace() || p.NotifyMembers || !p.KeepsState() {
		t.Errorf("member policy = %+v, want a 14 day name grace period that keeps state", p)
	}
	if raw, _ := json.Marshal(cfg.Redacted()); !strings.Contains(string(raw), `"member_policy_name_grace_days":14`) {
		t.Errorf("redacted config lacks the name grace period: %s", raw)
	}
}

func TestRedacted(t *testing.T) {
	cfg, err := load(t, with(map[string]string{"APP_ADMIN_TOKEN": "0123456789abcdef", "APP_SLACK_TOKEN": "xoxb-secret", "APP_SLACK_CHANNEL": "C1", "APP_SLACK_SIGNING_SECRET": "signing-secret"}))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(cfg.Redacted())
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"0123456789abcdef", "xoxb-secret", "signing-secret", "whsec", "BEGIN RSA"} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("redacted config leaks %q", secret)
		}
	}
	if !strings.Contains(string(raw), `"github_org":"acme"`) {
		t.Errorf("redacted config lacks non-secret values: %s", raw)
	}
}
