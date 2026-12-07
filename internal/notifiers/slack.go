// Package notifiers formats and sends Slack notifications.
package notifiers

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/slack-go/slack"

	"github.com/cruxstack/github-ops-app/internal/domain"
)

// requestTimeout bounds every Slack API request.
const requestTimeout = 30 * time.Second

// Slack limits a message to 50 blocks and a section's text to 3000
// characters. Messages stay under both so long reports are never rejected.
const (
	maxBlocks      = 50
	maxSectionText = 3000
	// maxListItems is the most items listed under one heading; the rest are
	// summarized as "...and N more".
	maxListItems = 100
)

// SlackChannels holds channel IDs for different notification types.
// Empty values fall back to the default channel.
type SlackChannels struct {
	Default        string
	PRBypass       string
	OktaSync       string
	OrphanedUsers  string
	SecurityAlerts string
}

// SlackMessages holds optional custom text for notifications. Empty values
// are left out. They are Slack mrkdwn written by the operator, so they are
// sent as is.
type SlackMessages struct {
	PRBypassFooterNote string
	// MemberPolicyFooterNote ends the direct messages to members who fail
	// the member policy, such as where to ask for help.
	MemberPolicyFooterNote string
}

// Options configures a SlackNotifier.
type Options struct {
	Token    string
	Channels SlackChannels
	Messages SlackMessages
	// APIURL overrides the Slack API URL, for tests.
	APIURL string
	// GitHubWebURL is the web URL of GitHub links, such as
	// https://github.com or a GitHub Enterprise Server URL.
	GitHubWebURL string
	HTTPClient   *http.Client
}

// SlackNotifier sends formatted messages to Slack channels.
type SlackNotifier struct {
	client       *slack.Client
	httpClient   *http.Client
	channels     SlackChannels
	messages     SlackMessages
	githubWebURL string
	// replyHost is the only host command replies are sent to
	replyHost string
}

// slackReplyHost is the host of the response URLs Slack sends with slash
// commands.
const slackReplyHost = "hooks.slack.com"

var _ domain.Notifier = (*SlackNotifier)(nil)

// New creates a SlackNotifier.
func New(opts Options) *SlackNotifier {
	var slackOpts []slack.Option
	if opts.APIURL != "" {
		slackOpts = append(slackOpts, slack.OptionAPIURL(opts.APIURL))
	}
	httpClient := opts.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: requestTimeout}
	}
	slackOpts = append(slackOpts, slack.OptionHTTPClient(httpClient))
	webURL := strings.TrimRight(opts.GitHubWebURL, "/")
	if webURL == "" {
		webURL = "https://github.com"
	}
	replyHost := slackReplyHost
	if opts.APIURL != "" {
		// tests point both at one mock server
		if u, err := url.Parse(opts.APIURL); err == nil {
			replyHost = u.Host
		}
	}
	return &SlackNotifier{
		client:       slack.New(opts.Token, slackOpts...),
		httpClient:   httpClient,
		channels:     opts.Channels,
		messages:     opts.Messages,
		githubWebURL: webURL,
		replyHost:    replyHost,
	}
}

// ReplyToCommand answers a slash command through its response URL, which
// must be a Slack URL, so a forged job cannot make the app send requests
// elsewhere.
func (s *SlackNotifier) ReplyToCommand(ctx context.Context, responseURL, text string) error {
	u, err := url.Parse(responseURL)
	if err != nil || u.Host != s.replyHost || (u.Scheme != "https" && s.replyHost == slackReplyHost) {
		return fmt.Errorf("failed to reply to slack command: response url is not a slack url")
	}
	msg := &slack.WebhookMessage{Text: text, ResponseType: slack.ResponseTypeEphemeral}
	if err := slack.PostWebhookCustomHTTPContext(ctx, responseURL, s.httpClient, msg); err != nil {
		return fmt.Errorf("failed to reply to slack command: %w", err)
	}
	return nil
}

// channelFor returns the channel for a notification type, falling back to
// the default if the type-specific channel is empty.
func (s *SlackNotifier) channelFor(typeChannel string) string {
	if typeChannel != "" {
		return typeChannel
	}
	return s.channels.Default
}

// Escape makes untrusted text safe to include in Slack mrkdwn, so text such
// as a PR title cannot mention channels or users or add links.
func Escape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

// link returns a mrkdwn link with escaped text.
func link(url, text string) string {
	if url == "" {
		return Escape(text)
	}
	return fmt.Sprintf("<%s|%s>", Escape(url), Escape(text))
}

// slackDate returns a mrkdwn date that Slack shows in each reader's time
// zone, such as "Dec 20, 2026 at 4:00 PM".
func slackDate(t time.Time) string {
	return fmt.Sprintf("<!date^%d^{date_short_pretty} at {time}|%s>", t.Unix(), t.UTC().Format("Jan 2, 2006 15:04 UTC"))
}

func mrkdwn(text string) *slack.TextBlockObject {
	return slack.NewTextBlockObject(slack.MarkdownType, text, false, false)
}

func section(text string) slack.Block {
	return slack.NewSectionBlock(mrkdwn(text), nil, nil)
}

func header(text string) slack.Block {
	return slack.NewHeaderBlock(slack.NewTextBlockObject(slack.PlainTextType, text, false, false))
}

// listSections returns sections with a heading followed by one line per
// item, split so each section's text fits Slack's limit. Items beyond
// maxListItems are summarized.
func listSections(heading string, lines []string) []slack.Block {
	if len(lines) == 0 {
		return nil
	}
	if len(lines) > maxListItems {
		more := len(lines) - maxListItems
		lines = append(lines[:maxListItems:maxListItems], fmt.Sprintf("_...and %d more_", more))
	}

	var blocks []slack.Block
	var b strings.Builder
	b.WriteString(heading)
	for _, line := range lines {
		line = truncateRunes(line, maxSectionText-len(heading)-2)
		if b.Len()+len(line)+1 > maxSectionText {
			blocks = append(blocks, section(b.String()))
			b.Reset()
		}
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(line)
	}
	return append(blocks, section(b.String()))
}

// codeFence opens and closes a code block.
const codeFence = "```"

// codeSections returns sections with a heading followed by lines in a code
// block, split so each section's text fits Slack's limit, each with its own
// block. Items beyond maxListItems are counted after the last block.
func codeSections(heading string, lines []string) []slack.Block {
	if len(lines) == 0 {
		return nil
	}
	more := 0
	if len(lines) > maxListItems {
		more = len(lines) - maxListItems
		lines = lines[:maxListItems]
	}

	// room for one line with the heading, the fences, and their newlines
	room := maxSectionText - len(heading) - 2*len(codeFence) - 3
	var blocks []slack.Block
	var b strings.Builder
	open := func(prefix string) {
		b.Reset()
		if prefix != "" {
			b.WriteString(prefix + "\n")
		}
		b.WriteString(codeFence)
	}
	closeBlock := func() {
		b.WriteString("\n" + codeFence)
		blocks = append(blocks, section(b.String()))
	}

	open(heading)
	empty := true
	for _, line := range lines {
		line = truncateRunes(codeText(line), room)
		if !empty && b.Len()+1+len(line)+1+len(codeFence) > maxSectionText {
			closeBlock()
			open("")
		}
		b.WriteString("\n" + line)
		empty = false
	}
	closeBlock()
	if more > 0 {
		blocks = append(blocks, slack.NewContextBlock("", mrkdwn(fmt.Sprintf("_...and %d more_", more))))
	}
	return blocks
}

// codeText makes untrusted text one safe line of a code block: escaped,
// with its whitespace collapsed, and without a fence that would end the
// block.
func codeText(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	return strings.ReplaceAll(Escape(s), codeFence, "'''")
}

// truncateRunes shortens s to at most n bytes without splitting a rune.
func truncateRunes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !isRuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func isRuneStart(b byte) bool {
	return b&0xC0 != 0x80
}

// limitBlocks keeps a message under Slack's block limit, replacing the
// blocks that don't fit with a note.
func limitBlocks(blocks []slack.Block) []slack.Block {
	if len(blocks) <= maxBlocks {
		return blocks
	}
	kept := blocks[: maxBlocks-1 : maxBlocks-1]
	return append(kept, slack.NewContextBlock("", mrkdwn(
		fmt.Sprintf("_%d more sections were left out; see the application logs for the full report._", len(blocks)-len(kept)))))
}
