package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/cruxstack/github-ops-app/internal/domain"
)

// stateMemberNotices is the state key of the member policy notices sent.
const stateMemberNotices = "member-policy-notices"

// memberNotices records the notices sent to members who still fail the
// member policy, by noticeID, so each member is told once about the same
// problems. A notice ID is short so the record fits an SSM parameter for
// hundreds of members.
type memberNotices struct {
	Sent []string `json:"sent"`
}

// stateNameGrace is the state key of when members began failing the
// member policy's name requirement.
const stateNameGrace = "member-policy-name-grace"

// nameGrace records the day each member who fails the name requirement was
// first found failing it, by lowercased login, as YYYY-MM-DD in UTC, so
// their grace period counts from that day.
type nameGrace struct {
	Since map[string]string `json:"since"`
}

// nameFailingSince reads when members began failing the name requirement.
// It returns an empty map when nothing is recorded.
func (a *App) nameFailingSince(ctx context.Context) (map[string]time.Time, error) {
	if a.state == nil {
		return nil, fmt.Errorf("failed to read state '%s': no state store", stateNameGrace)
	}
	raw, err := a.state.Get(ctx, stateNameGrace)
	if err != nil {
		return nil, fmt.Errorf("failed to read state '%s': %w", stateNameGrace, err)
	}
	since := make(map[string]time.Time)
	if raw == nil {
		return since, nil
	}
	var rec nameGrace
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, fmt.Errorf("failed to parse state '%s': %w", stateNameGrace, err)
	}
	for login, day := range rec.Since {
		t, err := time.Parse(time.DateOnly, day)
		if err != nil {
			return nil, fmt.Errorf("failed to parse day %q of github user '%s' in state '%s': %w", day, login, stateNameGrace, err)
		}
		since[strings.ToLower(login)] = t
	}
	return since, nil
}

// saveNameFailingSince records when members began failing the name
// requirement, if it changed. Failures are logged, since the sync itself
// succeeded.
func (a *App) saveNameFailingSince(ctx context.Context, prev, next map[string]time.Time) {
	if next == nil || maps.EqualFunc(prev, next, time.Time.Equal) {
		return
	}
	rec := nameGrace{Since: make(map[string]string, len(next))}
	for login, t := range next {
		rec.Since[login] = t.UTC().Format(time.DateOnly)
	}
	raw, err := json.Marshal(rec)
	if err == nil {
		err = a.state.Put(ctx, stateNameGrace, raw)
	}
	if err != nil {
		a.logger.ErrorContext(ctx, "failed to save when members began failing the name requirement; their grace periods may start again", "error", err.Error())
	}
}

// notifyMembers sends each member who fails the member policy a Slack
// direct message saying how to fix it, unless they were already sent one
// about the same problems. A member is told again when what they must fix
// changes, when their grace period ends and they are kept out of their
// teams, or when they comply and later fail again. Failures are logged,
// since the sync itself succeeded.
func (a *App) notifyMembers(ctx context.Context, result *domain.SyncResult) {
	if a.notifier == nil || a.state == nil || !a.cfg.MemberPolicy.NotifyMembers {
		return
	}

	prev, err := a.memberNotices(ctx)
	if err != nil {
		// unlike a report, a direct message must not repeat every run, so
		// none are sent until the record can be read
		a.logger.ErrorContext(ctx, "failed to read member policy notices, not notifying members", "error", err.Error())
		return
	}
	sent := make(map[string]bool, len(prev.Sent))
	for _, id := range prev.Sent {
		sent[id] = true
	}

	var keep []string
	if len(result.PolicyErrors) > 0 {
		// members who could not be checked may still fail the policy, so
		// their notices are kept
		keep = append(keep, prev.Sent...)
	}
	for _, m := range result.NonCompliant {
		id := noticeID(m)
		if sent[id] {
			keep = append(keep, id)
			continue
		}
		log := a.logger.With("github_user", m.Login)
		err := a.notifier.NotifyMember(ctx, &domain.PolicyNotice{
			Member:           m,
			GitHubOrg:        a.cfg.GitHub.Org,
			NameRequirement:  result.Policy.Name,
			SuggestedKeyType: result.Policy.SuggestedKeyType(),
			SecurityKeyType:  result.Policy.SuggestedSecurityKeyType(),
		})
		switch {
		case errors.Is(err, domain.ErrRecipientNotFound):
			log.WarnContext(ctx, "member who fails the member policy is not in slack", "error", err.Error())
			continue
		case err != nil:
			log.ErrorContext(ctx, "failed to send member policy notice", "error", err.Error())
			continue
		}
		log.InfoContext(ctx, "sent member policy notice", "violations", len(m.Violations))
		keep = append(keep, id)
	}

	slices.Sort(keep)
	keep = slices.Compact(keep)
	old := slices.Sorted(slices.Values(prev.Sent))
	if slices.Equal(keep, old) {
		return
	}
	raw, err := json.Marshal(memberNotices{Sent: keep})
	if err == nil {
		err = a.state.Put(ctx, stateMemberNotices, raw)
	}
	if err != nil {
		a.logger.ErrorContext(ctx, "failed to save member policy notices; members may be notified again", "error", err.Error())
	}
}

// memberNotices reads the record of the notices sent.
func (a *App) memberNotices(ctx context.Context) (memberNotices, error) {
	var notices memberNotices
	raw, err := a.state.Get(ctx, stateMemberNotices)
	if err != nil || raw == nil {
		return notices, err
	}
	if err := json.Unmarshal(raw, &notices); err != nil {
		return memberNotices{}, fmt.Errorf("failed to parse state '%s': %w", stateMemberNotices, err)
	}
	return notices, nil
}

// noticeID identifies a member, what they must fix, and whether they are
// kept out of their teams.
func noticeID(m *domain.NonCompliantMember) string {
	keys := make([]string, 0, len(m.Violations)+2)
	for _, v := range m.Violations {
		keys = append(keys, v.Key())
	}
	slices.Sort(keys)
	keys = append([]string{strings.ToLower(m.Login), fmt.Sprint("kept-out=", m.KeptOut)}, keys...)
	sum := sha256.Sum256([]byte(strings.Join(keys, "\n")))
	return hex.EncodeToString(sum[:4])
}
