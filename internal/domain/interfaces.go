package domain

import "context"

// GitHubClient defines the GitHub API operations the application uses.
// Implemented by internal/github/client.Client.
type GitHubClient interface {
	// CheckPRCompliance verifies whether a merged PR met the branch
	// protection and ruleset requirements of its base branch.
	CheckPRCompliance(ctx context.Context, owner, repo string, prNumber int) (*PRComplianceResult, error)

	// ResolveTeam returns the slug of the team with the given name. If the
	// team does not exist, it is created when create is true, and
	// ErrTeamNotFound is returned otherwise.
	ResolveTeam(ctx context.Context, name, privacy string, create bool) (string, error)

	// SyncTeamMembers adds and removes members to match desired state.
	SyncTeamMembers(ctx context.Context, teamSlug string, desiredMembers []string, safetyThreshold float64) (*TeamSyncResult, error)

	// GetTeamMembers returns the logins of all team members.
	GetTeamMembers(ctx context.Context, teamSlug string) ([]string, error)

	// ListOrgMembers returns the logins of all organization members.
	ListOrgMembers(ctx context.Context) ([]string, error)

	// GetAppSlug returns the GitHub App's slug.
	GetAppSlug(ctx context.Context) (string, error)

	// ListSecurityAlerts fetches the open security alerts across the org
	// that match query. It covers dependabot, code scanning, and secret
	// scanning alerts.
	ListSecurityAlerts(ctx context.Context, query SecurityAlertsQuery) (*SecurityAlertsReport, error)

	// GetUserName returns the name on a user's GitHub profile, or "".
	GetUserName(ctx context.Context, login string) (string, error)

	// ListUserSSHKeys returns a user's public SSH authentication and
	// signing keys.
	ListUserSSHKeys(ctx context.Context, login string) ([]SSHKey, error)
}

// MemberChecker checks group members' GitHub accounts against the member
// policy. Implemented by internal/policy.Checker.
type MemberChecker interface {
	// CheckMember returns how a member's GitHub account fails the policy,
	// or nothing if it complies. profile is what Okta knows about them.
	CheckMember(ctx context.Context, login string, profile UserProfile) ([]PolicyViolation, error)
}

// OktaClient defines the Okta API operations the application uses.
// Implemented by internal/okta.Client.
type OktaClient interface {
	// GetGroupsByPattern fetches all Okta groups matching a regex pattern.
	GetGroupsByPattern(ctx context.Context, pattern string) ([]*GroupInfo, error)

	// GetGroupInfo fetches details for a single Okta group by name.
	GetGroupInfo(ctx context.Context, groupName string) (*GroupInfo, error)
}

// Notifier defines the interface for sending notifications.
// Implemented by internal/notifiers.SlackNotifier.
type Notifier interface {
	// NotifyPRBypass sends a notification when branch protection is
	// bypassed.
	NotifyPRBypass(ctx context.Context, result *PRComplianceResult, repoFullName string) error

	// NotifyOktaSync sends a notification with Okta sync results.
	NotifyOktaSync(ctx context.Context, result *SyncResult, githubOrg string) error

	// NotifyMember sends a member a direct message saying how their GitHub
	// account fails the member policy and how to fix it. The member is
	// found by their email; ErrRecipientNotFound means no one has it.
	NotifyMember(ctx context.Context, notice *PolicyNotice) error

	// NotifyOrphanedUsers sends a notification about organization members
	// not in any synced teams.
	NotifyOrphanedUsers(ctx context.Context, report *OrphanedUsersReport) error

	// NotifySecurityAlerts sends a notification about stale security
	// alerts across the organization.
	NotifySecurityAlerts(ctx context.Context, report *SecurityAlertsReport, githubOrg string) error

	// ReplyToCommand answers a Slack slash command through the response
	// URL Slack sent with it. Only the user who ran the command sees the
	// reply.
	ReplyToCommand(ctx context.Context, responseURL, text string) error
}

// StateStore keeps small records that must outlive a run, such as what each
// report last posted and when. Implemented by internal/state.
type StateStore interface {
	// Get returns the record stored under key, or nil if there is none.
	Get(ctx context.Context, key string) ([]byte, error)

	// Put stores a record under key, replacing any record already there.
	Put(ctx context.Context, key string, value []byte) error
}
