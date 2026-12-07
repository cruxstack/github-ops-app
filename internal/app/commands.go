package app

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/slack-go/slack"

	"github.com/cruxstack/github-ops-app/internal/domain"
	"github.com/cruxstack/github-ops-app/internal/notifiers"
)

// maxSlackCommandBytes is the largest slash command request accepted.
const maxSlackCommandBytes = 64 << 10

// Job is an action someone asked for in Slack. It runs after Slack gets
// its response, since Slack waits only three seconds for one.
type Job struct {
	Action string `json:"action"`
	// SlackUser is the Slack user ID of who asked.
	SlackUser string `json:"slack_user,omitempty"`
	// ResponseURL is where the result goes, as a reply only that user sees.
	ResponseURL string `json:"response_url,omitempty"`
}

// Dispatcher starts a job outside the request that asked for it, such as in
// another Lambda invocation.
type Dispatcher func(ctx context.Context, job Job) error

// commandActions maps the slash command's words to actions.
var commandActions = map[string]string{
	"sync":            ActionOktaSync,
	"resync":          ActionOktaSync,
	"okta-sync":       ActionOktaSync,
	"security-alerts": ActionSecurityAlerts,
	"alerts":          ActionSecurityAlerts,
}

// slashCommand is the part of a slash command request the app reads.
type slashCommand struct {
	command     string
	text        string
	userID      string
	responseURL string
}

// handleSlackCommand answers the slash command. Requests must carry Slack's
// signature; the reply is shown only to who ran the command.
func (a *App) handleSlackCommand(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if !a.cfg.Slack.CommandsEnabled() {
		writeError(w, http.StatusNotFound, "not found")
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxSlackCommandBytes))
	if err != nil {
		writeError(w, http.StatusBadRequest, "failed to read request body")
		return
	}
	if err := verifySlackRequest(r.Header, body, a.cfg.Slack.SigningSecret); err != nil {
		a.logger.WarnContext(ctx, "rejected slack request with invalid signature", "error", err.Error())
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	form, err := url.ParseQuery(string(body))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid request")
		return
	}

	text := a.runSlackCommand(ctx, slashCommand{
		command:     form.Get("command"),
		text:        form.Get("text"),
		userID:      form.Get("user_id"),
		responseURL: form.Get("response_url"),
	})
	writeJSON(w, http.StatusOK, map[string]string{"response_type": slack.ResponseTypeEphemeral, "text": text})
}

// verifySlackRequest checks a request's signature and that it was signed
// within the last five minutes.
func verifySlackRequest(header http.Header, body []byte, secret string) error {
	sv, err := slack.NewSecretsVerifier(header, secret)
	if err != nil {
		return fmt.Errorf("failed to verify slack request: %w", err)
	}
	if _, err := sv.Write(body); err != nil {
		return fmt.Errorf("failed to verify slack request: %w", err)
	}
	if err := sv.Ensure(); err != nil {
		return fmt.Errorf("failed to verify slack request: %w", err)
	}
	return nil
}

// runSlackCommand starts what a slash command asks for and returns the
// reply. Anyone may ask for help; only allowed users may start an action.
func (a *App) runSlackCommand(ctx context.Context, cmd slashCommand) string {
	name := cmd.command
	if name == "" {
		name = a.cfg.SlackApp.Command
	}
	args := strings.Fields(strings.ToLower(cmd.text))
	if len(args) == 0 || args[0] == "help" {
		return a.commandHelp(name)
	}
	action, ok := commandActions[args[0]]
	if !ok {
		return fmt.Sprintf("I don't know `%s`.\n\n%s", notifiers.Escape(args[0]), a.commandHelp(name))
	}

	log := a.logger.With("action", action, "slack_user", cmd.userID)
	if !slices.Contains(a.cfg.Slack.CommandAllowedUsers, cmd.userID) {
		log.WarnContext(ctx, "refused slack command from a user who isn't allowed to run it")
		return fmt.Sprintf("You aren't allowed to run `%s %s`. An admin can allow it by adding your Slack user ID, `%s`, to `APP_SLACK_COMMAND_ALLOWED_USERS`.",
			notifiers.Escape(name), notifiers.Escape(args[0]), notifiers.Escape(cmd.userID))
	}
	if !a.actionEnabled(action) {
		return fmt.Sprintf("The %s isn't turned on here.", actionName(action))
	}

	job := Job{Action: action, SlackUser: cmd.userID, ResponseURL: cmd.responseURL}
	if err := a.dispatch(ctx, job); err != nil {
		log.ErrorContext(ctx, "failed to start job requested in slack", "error", err.Error())
		return fmt.Sprintf("Couldn't start the %s. The app's logs have the details.", actionName(action))
	}
	log.InfoContext(ctx, "started job requested in slack")
	return fmt.Sprintf("Started the %s. The report will be posted in %s, and I'll reply here when it's done.",
		actionName(action), a.channelMention(action))
}

func (a *App) commandHelp(name string) string {
	name = notifiers.Escape(name)
	lines := []string{fmt.Sprintf("*%s* commands:", name)}
	if a.actionEnabled(ActionOktaSync) {
		lines = append(lines, fmt.Sprintf("• `%s sync` syncs Okta groups to GitHub teams now and posts the report", name))
	}
	if a.actionEnabled(ActionSecurityAlerts) {
		lines = append(lines, fmt.Sprintf("• `%s security-alerts` posts the security alerts report now", name))
	}
	lines = append(lines, fmt.Sprintf("• `%s help` shows this", name))
	return strings.Join(lines, "\n")
}

func (a *App) actionEnabled(action string) bool {
	switch action {
	case ActionOktaSync:
		return a.okta != nil
	case ActionSecurityAlerts:
		return a.cfg.SecurityAlerts.Enabled
	}
	return false
}

func actionName(action string) string {
	switch action {
	case ActionOktaSync:
		return "Okta sync"
	case ActionSecurityAlerts:
		return "security alerts report"
	}
	return action
}

// channelMention returns a mention of the channel an action's report is
// posted in.
func (a *App) channelMention(action string) string {
	channel := a.cfg.Slack.Channel
	switch action {
	case ActionOktaSync:
		channel = cmp.Or(a.cfg.Slack.ChannelOktaSync, channel)
	case ActionSecurityAlerts:
		channel = cmp.Or(a.cfg.Slack.ChannelSecurityAlerts, channel)
	}
	return "<#" + channel + ">"
}

// dispatch starts a job after the response: with the Dispatcher, in the
// background, or, with neither, before the response.
func (a *App) dispatch(ctx context.Context, job Job) error {
	switch {
	case a.dispatcher != nil:
		return a.dispatcher(ctx, job)
	case a.background != nil:
		a.background.Go(func(ctx context.Context) { a.runJobAndLog(ctx, job) })
	default:
		a.runJobAndLog(ctx, job)
	}
	return nil
}

func (a *App) runJobAndLog(ctx context.Context, job Job) {
	if err := a.RunJob(ctx, job); err != nil {
		a.logger.ErrorContext(ctx, "job requested in slack failed",
			"action", job.Action,
			"slack_user", job.SlackUser,
			"error", err.Error())
	}
}

// RunJob runs a job started from Slack, posts its report whether or not it
// changed, and replies to who asked. The reply leaves out error details,
// which are returned and logged instead.
func (a *App) RunJob(ctx context.Context, job Job) error {
	a.logger.InfoContext(ctx, "running job requested in slack", "action", job.Action, "slack_user", job.SlackUser)

	var reply string
	var err error
	switch job.Action {
	case ActionOktaSync:
		var s syncSummary
		s, err = a.runOktaSync(ctx, true)
		switch {
		case err != nil:
			reply = "The Okta sync failed. The app's logs have the details."
		case s.queued:
			reply = fmt.Sprintf("An Okta sync was already running, so another will run when it finishes. Its report will be posted in %s.",
				a.channelMention(job.Action))
		default:
			reply = fmt.Sprintf("Okta sync finished: %d team(s), %d member(s) added, %d removed, %d team(s) with errors",
				s.teams, s.added, s.removed, s.failed)
			if s.nonCompliant > 0 {
				reply += fmt.Sprintf(", %d member(s) out of compliance", s.nonCompliant)
			}
			reply += fmt.Sprintf(". The report is in %s.", a.channelMention(job.Action))
		}
	case ActionSecurityAlerts:
		var alerts *domain.SecurityAlertsReport
		alerts, err = a.runSecurityAlerts(ctx, true)
		switch {
		case err != nil:
			reply = "The security alerts report failed. The app's logs have the details."
		case !alerts.HasAlerts() && !alerts.HasErrors():
			reply = fmt.Sprintf("No open alerts older than %d days with severity %s or above.",
				alerts.MinAgeDays, notifiers.Escape(alerts.MinSeverity))
		default:
			reply = fmt.Sprintf("Found %d open alert(s) across %d repository(s), and %d source(s) failed. The report is in %s.",
				alerts.TotalAlerts, alerts.RepoCount(), len(alerts.Errors), a.channelMention(job.Action))
		}
	default:
		err = fmt.Errorf("%w '%s'", domain.ErrUnknownAction, job.Action)
		reply = "That command isn't supported."
	}

	if job.ResponseURL != "" && a.notifier != nil {
		if replyErr := a.notifier.ReplyToCommand(ctx, job.ResponseURL, reply); replyErr != nil {
			a.logger.WarnContext(ctx, "failed to reply to slack command", "action", job.Action, "error", replyErr.Error())
		}
	}
	if err != nil {
		return fmt.Errorf("failed to run %s requested by slack user %s: %w", job.Action, job.SlackUser, err)
	}
	return nil
}
