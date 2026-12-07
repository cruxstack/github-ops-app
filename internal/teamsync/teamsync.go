// Package teamsync syncs the members of Okta groups to GitHub teams. It
// depends only on the domain interfaces.
package teamsync

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cruxstack/github-ops-app/internal/domain"
)

// policyConcurrency is how many members' accounts are checked against the
// member policy at once.
const policyConcurrency = 8

// teamNameInvalidChars matches the characters replaced with a hyphen when a
// team name is derived from an Okta group name.
var teamNameInvalidChars = regexp.MustCompile(`[^a-z0-9-]+`)

// Syncer syncs Okta groups to GitHub teams according to a set of rules.
type Syncer struct {
	okta            domain.OktaClient
	github          domain.GitHubClient
	rules           []domain.SyncRule
	safetyThreshold float64
	logger          *slog.Logger
	// checker checks members against policy; nil when there is none
	checker domain.MemberChecker
	policy  domain.MemberPolicy
	// nameSince is when each member was first found failing the name
	// requirement, by lowercased login; nil when it is unknown
	nameSince map[string]time.Time
	now       func() time.Time
}

// Option configures a Syncer.
type Option func(*Syncer)

// WithMemberPolicy checks each member's GitHub account against policy with
// checker before their team is synced. Members whose accounts fail it are
// reported, and, when the policy is enforced, kept out of the team, so
// they are removed from it if they are in it; they stay in the
// organization. A member whose account can't be checked is synced as
// usual, so a failing API never removes anyone.
func WithMemberPolicy(checker domain.MemberChecker, policy domain.MemberPolicy) Option {
	return func(s *Syncer) {
		if policy.Enabled() {
			s.checker, s.policy = checker, policy
		}
	}
}

// WithNameGrace gives members who fail the policy's name requirement its
// grace period, counted from since: the day each was first found failing
// it, by lowercased login, as the last sync's SyncResult.NameFailingSince
// gave it. Members missing from since begin their grace period now. A nil
// since, or no WithNameGrace, means the record couldn't be read, so no
// member's grace period ends.
func WithNameGrace(since map[string]time.Time) Option {
	return func(s *Syncer) {
		s.nameSince = since
	}
}

// NewSyncer creates a Syncer.
func NewSyncer(okta domain.OktaClient, github domain.GitHubClient, rules []domain.SyncRule, safetyThreshold float64, logger *slog.Logger, opts ...Option) *Syncer {
	s := &Syncer{
		okta:            okta,
		github:          github,
		rules:           rules,
		safetyThreshold: safetyThreshold,
		logger:          logger,
		now:             time.Now,
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// syncRun is the state of one Sync.
type syncRun struct {
	// claimed maps each team synced in this run to the group synced into
	// it, since a second group would remove the first group's members
	claimed map[string]string
	// checks holds each member's policy check, by lowercased login, so a
	// member of several groups is checked once
	checks map[string]*memberCheck
	now    time.Time
}

// memberCheck is the result of checking one member against the policy.
type memberCheck struct {
	login      string
	profile    domain.UserProfile
	violations []domain.PolicyViolation
	err        error
	// teams are the teams the member was kept out of, or would have been
	teams []string
	// keptOut is true when the member is kept out of their teams
	keptOut bool
	// nameSince is when the member was first found failing the name
	// requirement, and nameDeadline when their grace period ends; both
	// are zero without a grace period
	nameSince, nameDeadline time.Time
}

// Sync runs every enabled rule and returns a report per synced group. A
// rule that fails is reported and the others still run; Sync returns an
// error only when every enabled rule failed.
func (s *Syncer) Sync(ctx context.Context) (*domain.SyncResult, error) {
	result := &domain.SyncResult{}
	run := &syncRun{claimed: make(map[string]string), checks: make(map[string]*memberCheck), now: s.now()}
	var enabled, failed int
	defer func() { s.addPolicyResults(result, run) }()

	for _, rule := range s.rules {
		if !rule.IsEnabled() {
			continue
		}
		enabled++

		reports, err := s.syncRule(ctx, rule, run)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			failed++
			s.logger.ErrorContext(ctx, "sync rule failed", "rule", rule.GetName(), "error", err.Error())
			result.Reports = append(result.Reports, &domain.SyncReport{
				Rule:      rule.GetName(),
				OktaGroup: rule.OktaGroupName,
				Errors:    []string{err.Error()},
			})
			continue
		}
		result.Reports = append(result.Reports, reports...)
	}

	if enabled > 0 && failed == enabled {
		return result, fmt.Errorf("all %d sync rules failed", failed)
	}
	return result, nil
}

// addPolicyResults adds the members who failed the policy, and those who
// could not be checked, to result.
func (s *Syncer) addPolicyResults(result *domain.SyncResult, run *syncRun) {
	if s.checker == nil {
		return
	}
	result.Policy = s.policy
	checks := make([]*memberCheck, 0, len(run.checks))
	for _, c := range run.checks {
		checks = append(checks, c)
	}
	slices.SortFunc(checks, func(a, b *memberCheck) int {
		return cmp.Compare(strings.ToLower(a.login), strings.ToLower(b.login))
	})
	for _, c := range checks {
		switch {
		case c.err != nil:
			result.PolicyErrors = append(result.PolicyErrors, c.err.Error())
		case len(c.violations) > 0:
			result.NonCompliant = append(result.NonCompliant, &domain.NonCompliantMember{
				Login:        c.login,
				Email:        c.profile.Email,
				Violations:   c.violations,
				Teams:        c.teams,
				KeptOut:      c.keptOut,
				NameDeadline: c.nameDeadline,
			})
		}
	}
	result.NameFailingSince = s.nextNameSince(result, run)
}

// nextNameSince returns when each member who fails the name requirement
// was first found failing it, for the next sync. A member who wasn't
// checked keeps their day only if the sync had errors, since they may
// still be in a group that couldn't be read; otherwise they left every
// group, and begin a new grace period if they return.
func (s *Syncer) nextNameSince(result *domain.SyncResult, run *syncRun) map[string]time.Time {
	if !s.policy.HasNameGrace() || s.nameSince == nil {
		return nil
	}
	next := make(map[string]time.Time)
	for key, c := range run.checks {
		if !c.nameSince.IsZero() {
			next[key] = c.nameSince
		}
	}
	if result.HasErrors() {
		for key, since := range s.nameSince {
			if c, ok := run.checks[key]; !ok || c.err != nil {
				next[key] = since
			}
		}
	}
	return next
}

// syncRule syncs every group a rule matches.
func (s *Syncer) syncRule(ctx context.Context, rule domain.SyncRule, run *syncRun) ([]*domain.SyncReport, error) {
	var groups []*domain.GroupInfo
	switch {
	case rule.OktaGroupPattern != "":
		matched, err := s.okta.GetGroupsByPattern(ctx, rule.OktaGroupPattern)
		if err != nil {
			return nil, fmt.Errorf("failed to match okta groups with pattern '%s': %w", rule.OktaGroupPattern, err)
		}
		groups = matched
	case rule.OktaGroupName != "":
		group, err := s.okta.GetGroupInfo(ctx, rule.OktaGroupName)
		if err != nil {
			return nil, fmt.Errorf("failed to fetch okta group '%s': %w", rule.OktaGroupName, err)
		}
		groups = []*domain.GroupInfo{group}
	default:
		return nil, fmt.Errorf("rule '%s' has neither okta_group_pattern nor okta_group_name", rule.GetName())
	}

	reports := make([]*domain.SyncReport, 0, len(groups))
	for _, group := range groups {
		reports = append(reports, s.syncGroup(ctx, rule, group, run))
	}
	return reports, nil
}

// TeamName derives the GitHub team name for an Okta group under a rule.
func TeamName(oktaGroupName string, rule domain.SyncRule) string {
	if rule.GitHubTeamName != "" {
		return rule.GitHubTeamName
	}
	name := strings.TrimPrefix(oktaGroupName, rule.StripPrefix)
	name = strings.ToLower(rule.GitHubTeamPrefix + name)
	name = teamNameInvalidChars.ReplaceAllString(name, "-")
	return strings.Trim(name, "-")
}

// syncGroup syncs one Okta group to its GitHub team and reports the result.
func (s *Syncer) syncGroup(ctx context.Context, rule domain.SyncRule, group *domain.GroupInfo, run *syncRun) *domain.SyncReport {
	teamName := TeamName(group.Name, rule)
	report := &domain.SyncReport{
		Rule:                       rule.GetName(),
		OktaGroup:                  group.Name,
		GitHubTeam:                 teamName,
		MembersSkippedNoGHUsername: group.SkippedNoGitHubUsername,
		Errors:                     []string{},
	}
	fail := func(format string, args ...any) *domain.SyncReport {
		report.Errors = append(report.Errors, fmt.Sprintf(format, args...))
		return report
	}

	if group.Err != nil {
		return fail("failed to fetch members of okta group '%s': %v", group.Name, group.Err)
	}
	if teamName == "" {
		return fail("okta group '%s' maps to an empty team name", group.Name)
	}
	if len(group.SkippedNoGitHubUsername) > 0 {
		s.logger.WarnContext(ctx, "okta users skipped without a valid github username",
			"group", group.Name,
			"count", len(group.SkippedNoGitHubUsername))
	}

	slug, err := s.github.ResolveTeam(ctx, teamName, rule.Privacy(), rule.CreateTeamIfMissing)
	if err != nil {
		return fail("failed to resolve team '%s': %v", teamName, err)
	}
	report.GitHubTeam = slug
	report.TeamResolved = true

	if other, ok := run.claimed[slug]; ok {
		return fail("team '%s' is already synced from okta group '%s' in this run; skipping okta group '%s'", slug, other, group.Name)
	}
	run.claimed[slug] = group.Name

	if !rule.ShouldSyncMembers() {
		return report
	}

	desired := group.Members
	if s.checker != nil {
		desired, report.MembersNonCompliant = s.applyPolicy(ctx, run, slug, group)
		if len(report.MembersNonCompliant) > 0 {
			s.logger.InfoContext(ctx, "okta group members fail the member policy",
				"group", group.Name,
				"team", slug,
				"members", report.MembersNonCompliant,
				"enforced", s.policy.Enforce)
		}
	}

	result, err := s.github.SyncTeamMembers(ctx, slug, desired, s.safetyThreshold)
	if err != nil {
		return fail("failed to sync members of team '%s': %v", slug, err)
	}
	report.MembersAdded = result.MembersAdded
	report.MembersRemoved = result.MembersRemoved
	report.MembersSkippedExternal = result.MembersSkippedExternal
	report.Members = result.Members
	report.Errors = append(report.Errors, result.Errors...)
	return report
}

// applyPolicy checks a group's members against the policy and returns the
// members to sync to the team, and those who fail the policy. Members who
// fail it are synced only when the policy isn't enforced.
func (s *Syncer) applyPolicy(ctx context.Context, run *syncRun, slug string, group *domain.GroupInfo) (desired, failing []string) {
	s.checkMembers(ctx, run, group)
	desired = make([]string, 0, len(group.Members))
	for _, member := range group.Members {
		c := run.checks[strings.ToLower(member)]
		if c.err == nil && len(c.violations) > 0 {
			failing = append(failing, member)
			c.teams = append(c.teams, slug)
			if c.keptOut {
				continue
			}
		}
		desired = append(desired, member)
	}
	return desired, failing
}

// checkMembers checks the group's members who haven't been checked in this
// run, a few at a time.
func (s *Syncer) checkMembers(ctx context.Context, run *syncRun, group *domain.GroupInfo) {
	var pending []*memberCheck
	for _, member := range group.Members {
		key := strings.ToLower(member)
		if _, ok := run.checks[key]; ok {
			continue
		}
		c := &memberCheck{login: member, profile: group.Profile(member)}
		run.checks[key] = c
		pending = append(pending, c)
	}

	sem := make(chan struct{}, policyConcurrency)
	var wg sync.WaitGroup
	for _, c := range pending {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			c.violations, c.err = s.checker.CheckMember(ctx, c.login, c.profile)
		})
	}
	wg.Wait()
	for _, c := range pending {
		s.decide(c, run.now)
	}
}

// decide sets whether a checked member is kept out of their teams. A
// member who fails only the name requirement keeps their teams until
// their grace period ends; when it is unknown when it began, they keep
// them in this sync.
func (s *Syncer) decide(c *memberCheck, now time.Time) {
	if c.err != nil || len(c.violations) == 0 || !s.policy.Enforce {
		return
	}
	keyFails, nameFails := false, false
	for _, v := range c.violations {
		switch v.Kind {
		case domain.ViolationName:
			nameFails = true
		default:
			keyFails = true
		}
	}
	nameKeepsOut := nameFails
	if nameFails && s.policy.HasNameGrace() {
		nameKeepsOut = false
		if s.nameSince != nil {
			since, ok := s.nameSince[strings.ToLower(c.login)]
			if !ok {
				y, m, d := now.UTC().Date()
				since = time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
			}
			c.nameSince, c.nameDeadline = since, s.policy.NameDeadline(since)
			nameKeepsOut = !now.Before(c.nameDeadline)
		}
	}
	c.keptOut = keyFails || nameKeepsOut
}

// DetectOrphanedUsers finds organization members who are in none of the
// teams a sync covered. It uses the member lists the sync ended with, and
// reads the members of teams whose members were not synced. Members who
// fail the member policy are left out, since the sync report lists them.
// It returns an error rather than report a team's members as orphaned when
// the result is incomplete or a team's members can't be read.
func (s *Syncer) DetectOrphanedUsers(ctx context.Context, result *domain.SyncResult) (*domain.OrphanedUsersReport, error) {
	if !result.Complete() {
		return nil, errors.New("not every synced team was found, so its members are unknown")
	}

	known := make(map[string][]string)
	for _, report := range result.Reports {
		if report.Members != nil {
			known[report.GitHubTeam] = report.Members
		}
	}

	covered := make(map[string]bool)
	for _, team := range result.ManagedTeams() {
		members, ok := known[team]
		if !ok {
			var err error
			if members, err = s.github.GetTeamMembers(ctx, team); err != nil {
				return nil, err
			}
		}
		for _, member := range members {
			covered[strings.ToLower(member)] = true
		}
	}

	orgMembers, err := s.github.ListOrgMembers(ctx)
	if err != nil {
		return nil, err
	}
	for _, m := range result.NonCompliant {
		covered[strings.ToLower(m.Login)] = true
	}
	report := &domain.OrphanedUsersReport{OrphanedUsers: []string{}}
	for _, member := range orgMembers {
		if !covered[strings.ToLower(member)] {
			report.OrphanedUsers = append(report.OrphanedUsers, member)
		}
	}
	return report, nil
}
