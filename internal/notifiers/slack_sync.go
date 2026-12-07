package notifiers

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/slack-go/slack"

	"github.com/cruxstack/github-ops-app/internal/domain"
)

// maxMembersPerTeam is the most members named per team in a sync report's
// changes; the rest are counted.
const maxMembersPerTeam = 20

// NotifyOktaSync posts the Okta sync report. The message stays short so
// errors stand out: totals, the teams that changed, and the errors, in a
// code block. The details go in a reply in its thread: who was added and
// removed, who fails the member policy, the unchanged teams, and the
// members who were skipped.
func (s *SlackNotifier) NotifyOktaSync(ctx context.Context, result *domain.SyncResult, githubOrg string) error {
	if result == nil || len(result.Reports) == 0 {
		return nil
	}

	var added, removed int
	var changed, changes, unchanged, errs []string
	skippedExternal, skippedNoUsername := lineSet{}, lineSet{}
	for _, r := range result.Reports {
		added += len(r.MembersAdded)
		removed += len(r.MembersRemoved)

		team := s.teamLink(githubOrg, r.GitHubTeam)
		switch {
		case r.HasChanges():
			changed = append(changed, fmt.Sprintf("• %s (+%d, -%d)", team, len(r.MembersAdded), len(r.MembersRemoved)))
			changes = append(changes, fmt.Sprintf("• %s: %s", team, memberChanges(r)))
		case !r.HasErrors():
			unchanged = append(unchanged, "• "+team)
		}

		label := r.GitHubTeam
		if label == "" {
			label = "rule " + r.Rule
		}
		for _, e := range r.Errors {
			errs = append(errs, label+": "+e)
		}
		for _, m := range r.MembersSkippedExternal {
			skippedExternal.add("• `" + Escape(m) + "`")
		}
		for _, m := range r.MembersSkippedNoGHUsername {
			skippedNoUsername.add("• " + Escape(m))
		}
	}
	for _, e := range result.PolicyErrors {
		errs = append(errs, "member policy: "+e)
	}

	title := "✅ Okta Team Sync Complete"
	if len(errs) > 0 {
		title = "⚠️ Okta Team Sync Finished With Errors"
	}
	fields := []*slack.TextBlockObject{
		mrkdwn(fmt.Sprintf("*Teams Processed*\n%d", len(result.Reports))),
		mrkdwn(fmt.Sprintf("*Errors*\n%d", len(errs))),
		mrkdwn(fmt.Sprintf("*Members Added*\n%d", added)),
		mrkdwn(fmt.Sprintf("*Members Removed*\n%d", removed)),
	}
	keptOut, inGrace := s.nonCompliantLines(result, githubOrg)
	if result.Policy.Enabled() {
		mode := "Enforced"
		if !result.Policy.Enforce {
			mode = "Report only"
		}
		count := fmt.Sprint(len(result.NonCompliant))
		if len(inGrace) > 0 {
			count += fmt.Sprintf(" (%d in grace period)", len(inGrace))
		}
		fields = append(fields,
			mrkdwn("*Out Of Compliance*\n"+count),
			mrkdwn("*Member Policy*\n"+mode))
	}
	blocks := []slack.Block{header(title), slack.NewSectionBlock(nil, fields, nil)}
	if len(changed) > 0 {
		blocks = append(blocks, slack.NewDividerBlock())
		blocks = append(blocks, listSections("*Teams With Changes*", changed)...)
	}
	if len(errs) > 0 {
		blocks = append(blocks, slack.NewDividerBlock())
		blocks = append(blocks, codeSections("*Errors*", errs)...)
	}

	policyHeading := "*Out Of Compliance* (kept out of the teams listed)"
	if !result.Policy.Enforce {
		policyHeading = "*Out Of Compliance* (not enforced)"
	}
	var thread []slack.Block
	for _, list := range []struct {
		heading string
		lines   []string
	}{
		{"*Changes*", changes},
		{policyHeading, keptOut},
		{"*Out Of Compliance: Grace Period* (still in the teams listed)", inGrace},
		{"*Teams With No Changes*", unchanged},
		{"*Skipped: Not Organization Members*", skippedExternal.sorted()},
		{"*Skipped: No GitHub Username In Okta*", skippedNoUsername.sorted()},
	} {
		if len(list.lines) == 0 {
			continue
		}
		if len(thread) > 0 {
			thread = append(thread, slack.NewDividerBlock())
		}
		thread = append(thread, listSections(list.heading, list.lines)...)
	}

	var inThread []string
	if len(changes) > 0 {
		inThread = append(inThread, "who was added and removed")
	}
	if n := len(result.NonCompliant); n > 0 {
		inThread = append(inThread, plural(n, "member")+" out of compliance")
	}
	if len(unchanged) > 0 {
		inThread = append(inThread, plural(len(unchanged), "unchanged team"))
	}
	if n := len(skippedExternal) + len(skippedNoUsername); n > 0 {
		inThread = append(inThread, plural(n, "skipped member"))
	}
	if len(inThread) > 0 {
		blocks = append(blocks, slack.NewContextBlock("", mrkdwn("🧵 In the thread: "+strings.Join(inThread, ", "))))
	}

	channel, ts, err := s.post(ctx, s.channelFor(s.channels.OktaSync),
		fmt.Sprintf("Okta sync: %d teams, +%d/-%d members, %d errors", len(result.Reports), added, removed, len(errs)), blocks)
	if err != nil {
		return fmt.Errorf("failed to post okta sync notification to slack: %w", err)
	}
	if len(thread) == 0 {
		return nil
	}
	if _, _, err := s.post(ctx, channel, "Okta sync details", thread, slack.MsgOptionTS(ts)); err != nil {
		return fmt.Errorf("failed to post okta sync details to the slack thread of message %s: %w", ts, err)
	}
	return nil
}

// nonCompliantLines lists the members who fail the member policy, how, and
// their teams: those kept out of their teams, or every member when the
// policy isn't enforced, and those who keep them until their grace period
// for their profile name ends.
func (s *SlackNotifier) nonCompliantLines(result *domain.SyncResult, githubOrg string) (keptOut, inGrace []string) {
	for _, m := range result.NonCompliant {
		problems := make([]string, 0, len(m.Violations))
		for _, v := range m.Violations {
			problems = append(problems, Escape(v.String()))
		}
		teams := make([]string, 0, len(m.Teams))
		for _, t := range m.Teams {
			teams = append(teams, s.teamLink(githubOrg, t))
		}
		line := fmt.Sprintf("• `%s`: %s (%s)", Escape(m.Login), strings.Join(problems, "; "), strings.Join(teams, ", "))
		switch {
		case !result.Policy.Enforce || m.KeptOut:
			keptOut = append(keptOut, line)
		case !m.NameDeadline.IsZero():
			inGrace = append(inGrace, line+" until "+slackDate(m.NameDeadline))
		default:
			inGrace = append(inGrace, line)
		}
	}
	return keptOut, inGrace
}

// memberChanges names the members a sync added to and removed from a team.
func memberChanges(r *domain.SyncReport) string {
	var parts []string
	if len(r.MembersAdded) > 0 {
		parts = append(parts, "added "+codeList(r.MembersAdded))
	}
	if len(r.MembersRemoved) > 0 {
		parts = append(parts, "removed "+codeList(r.MembersRemoved))
	}
	return strings.Join(parts, "; ")
}

// codeList formats logins as code, counting those beyond maxMembersPerTeam.
func codeList(logins []string) string {
	shown := logins
	if len(shown) > maxMembersPerTeam {
		shown = shown[:maxMembersPerTeam]
	}
	quoted := make([]string, 0, len(shown))
	for _, login := range shown {
		quoted = append(quoted, "`"+Escape(login)+"`")
	}
	list := strings.Join(quoted, ", ")
	if more := len(logins) - len(shown); more > 0 {
		list += fmt.Sprintf(" and %d more", more)
	}
	return list
}

// teamLink returns a mrkdwn link to a team.
func (s *SlackNotifier) teamLink(org, slug string) string {
	if slug == "" {
		return "_unknown team_"
	}
	return link(fmt.Sprintf("%s/orgs/%s/teams/%s", s.githubWebURL, org, slug), slug)
}

// lineSet collects lines once each, since a member skipped in several
// groups is listed once.
type lineSet map[string]bool

func (l lineSet) add(line string) { l[line] = true }

func (l lineSet) sorted() []string {
	lines := make([]string, 0, len(l))
	for line := range l {
		lines = append(lines, line)
	}
	slices.SortFunc(lines, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	return lines
}

// plural returns n and noun, adding an s unless n is 1.
func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}
