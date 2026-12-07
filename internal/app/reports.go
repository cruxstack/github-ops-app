package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cruxstack/github-ops-app/internal/config"
	"github.com/cruxstack/github-ops-app/internal/domain"
)

// Report keys name each report's record in the state store.
const (
	reportOktaSync       = "okta-sync"
	reportOrphanedUsers  = "orphaned-users"
	reportSecurityAlerts = "security-alerts"
)

// report is the result of a scheduled check, to post to Slack.
type report struct {
	key string
	// fingerprint identifies what the report says, apart from changes the
	// run made, so an unchanged report can be told apart from a new one
	fingerprint string
	// empty is true when there is nothing to post, such as no stale alerts
	empty bool
	// changed is true when the run made changes, such as adding team
	// members, which are always posted
	changed bool
	// requested is true when someone asked for the run, which is always
	// posted
	requested bool
	send      func(ctx context.Context) error
}

// reportState is what a report last posted, and when.
type reportState struct {
	Fingerprint string    `json:"fingerprint"`
	PostedAt    time.Time `json:"posted_at"`
}

// postReport sends a report. When reports repeat daily, a report that
// hasn't changed since it was last posted is sent only if it hasn't been
// posted since the day's report time. An empty report is never sent, but
// is remembered, so the report is posted when it has something again.
func (a *App) postReport(ctx context.Context, r report) {
	if a.notifier == nil {
		return
	}
	log := a.logger.With("report", r.key)
	daily := a.cfg.Reports.Repeat == config.ReportRepeatDaily
	if !daily {
		if !r.empty {
			a.sendReport(ctx, r)
		}
		return
	}

	now := a.now()
	last, err := a.reportState(ctx, r.key)
	if err != nil {
		// a duplicate post is better than a missed one
		log.WarnContext(ctx, "failed to read report state, posting the report", "error", err.Error())
	}
	unchanged := err == nil && last.Fingerprint == r.fingerprint
	switch {
	case r.empty:
		if !unchanged {
			a.saveReportState(ctx, r.key, reportState{Fingerprint: r.fingerprint, PostedAt: now})
		}
		return
	case unchanged && !r.changed && !r.requested && !last.PostedAt.Before(a.reportsDue(now)):
		log.DebugContext(ctx, "report unchanged since it was last posted, skipping", "posted_at", last.PostedAt)
		return
	}
	if a.sendReport(ctx, r) {
		a.saveReportState(ctx, r.key, reportState{Fingerprint: r.fingerprint, PostedAt: now})
	}
}

// sendReport sends a report and returns true if it was sent. A failure is
// logged, since notifications are optional.
func (a *App) sendReport(ctx context.Context, r report) bool {
	if err := r.send(ctx); err != nil {
		a.logger.ErrorContext(ctx, "failed to send report notification", "report", r.key, "error", err.Error())
		return false
	}
	return true
}

// reportsDue returns the latest daily report time at or before now. A report
// posted before it is due again.
func (a *App) reportsDue(now time.Time) time.Time {
	at, loc := a.cfg.Reports.DailyTime, a.cfg.Reports.Location
	if loc == nil {
		loc = time.UTC
	}
	local := now.In(loc)
	due := time.Date(local.Year(), local.Month(), local.Day(), at.Hour, at.Minute, 0, 0, loc)
	if due.After(now) {
		due = time.Date(local.Year(), local.Month(), local.Day()-1, at.Hour, at.Minute, 0, 0, loc)
	}
	return due
}

func (a *App) reportState(ctx context.Context, key string) (reportState, error) {
	var st reportState
	raw, err := a.state.Get(ctx, key)
	if err != nil || raw == nil {
		return st, err
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return reportState{}, fmt.Errorf("failed to parse state of report '%s': %w", key, err)
	}
	return st, nil
}

// saveReportState records what a report posted. A failure is logged: at
// worst, the report is posted again on the next run.
func (a *App) saveReportState(ctx context.Context, key string, st reportState) {
	raw, err := json.Marshal(st)
	if err == nil {
		err = a.state.Put(ctx, key, raw)
	}
	if err != nil {
		a.logger.WarnContext(ctx, "failed to save report state", "report", key, "error", err.Error())
	}
}

// fingerprint hashes lines regardless of their order.
func fingerprint(lines []string) string {
	slices.Sort(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:16])
}

// oktaSyncFingerprint covers the teams synced, which of them failed, the
// members skipped, and the members who fail the member policy and how.
// Members added and removed are changes, which are posted anyway. Error
// text is left out, since it can differ from one run to the next for the
// same failure.
func oktaSyncFingerprint(result *domain.SyncResult) string {
	var lines []string
	for _, m := range result.NonCompliant {
		for _, v := range m.Violations {
			lines = append(lines, "non-compliant "+strings.ToLower(m.Login)+" "+v.Key())
		}
		if m.KeptOut {
			lines = append(lines, "kept-out "+strings.ToLower(m.Login))
		}
	}
	if len(result.PolicyErrors) > 0 {
		lines = append(lines, "policy-errors")
	}
	for _, r := range result.Reports {
		team := strings.Join([]string{r.Rule, r.OktaGroup, r.GitHubTeam}, "|")
		lines = append(lines, "team "+team)
		if r.HasErrors() {
			lines = append(lines, "failed "+team)
		}
		for _, m := range r.MembersSkippedExternal {
			lines = append(lines, "external "+team+" "+m)
		}
		for _, m := range r.MembersSkippedNoGHUsername {
			lines = append(lines, "no-github-username "+team+" "+m)
		}
	}
	return fingerprint(lines)
}

func orphanedUsersFingerprint(users []string) string {
	lines := make([]string, 0, len(users))
	for _, u := range users {
		lines = append(lines, strings.ToLower(u))
	}
	return fingerprint(lines)
}

// securityAlertsFingerprint covers which alerts are open and which sources
// failed, but not the alerts' ages, which change every day.
func securityAlertsFingerprint(r *domain.SecurityAlertsReport) string {
	var lines []string
	for repo, alerts := range r.AlertsByRepo {
		for _, alert := range alerts {
			lines = append(lines, fmt.Sprintf("alert %s %s #%d %s", alert.Type, repo, alert.Number, alert.Severity))
		}
	}
	for _, e := range r.Errors {
		lines = append(lines, "error "+e)
	}
	return fingerprint(lines)
}
