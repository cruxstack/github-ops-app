package notifiers

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/slack-go/slack"

	"github.com/cruxstack/github-ops-app/internal/domain"
)

// slackUserNotFound is the error Slack returns when no user has an email.
const slackUserNotFound = "users_not_found"

// NotifyMember sends a member a direct message from the app saying how
// their GitHub account fails the member policy and how to fix it. They are
// found in Slack by their Okta email, which needs the users:read.email
// scope.
func (s *SlackNotifier) NotifyMember(ctx context.Context, notice *domain.PolicyNotice) error {
	if notice == nil || notice.Member == nil {
		return errors.New("failed to notify member: notice has no member")
	}
	m := notice.Member
	if m.Email == "" {
		return fmt.Errorf("failed to notify github user '%s': no email in okta: %w", m.Login, domain.ErrRecipientNotFound)
	}
	user, err := s.client.GetUserByEmailContext(ctx, m.Email)
	if err != nil {
		var slackErr slack.SlackErrorResponse
		if errors.As(err, &slackErr) && slackErr.Err == slackUserNotFound {
			err = domain.ErrRecipientNotFound
		}
		return fmt.Errorf("failed to find slack user with email '%s' for github user '%s': %w", m.Email, m.Login, err)
	}

	_, _, err = s.post(ctx, user.ID,
		fmt.Sprintf("Your GitHub account %s doesn't meet %s's requirements", m.Login, notice.GitHubOrg),
		s.memberNoticeBlocks(notice))
	if err != nil {
		return fmt.Errorf("failed to send member policy notice to github user '%s' in slack: %w", m.Login, err)
	}
	return nil
}

// memberNoticeBlocks says what a member must fix: the keys to replace, and
// their profile name.
func (s *SlackNotifier) memberNoticeBlocks(n *domain.PolicyNotice) []slack.Block {
	m := n.Member
	teams := make([]string, 0, len(m.Teams))
	for _, t := range m.Teams {
		teams = append(teams, s.teamLink(n.GitHubOrg, t))
	}
	teamList := strings.Join(teams, ", ")
	intro := fmt.Sprintf("Your GitHub account %s doesn't meet the requirements for accounts in the *%s* organization.",
		link(s.githubWebURL+"/"+m.Login, m.Login), Escape(n.GitHubOrg))
	switch {
	case m.KeptOut:
		intro += " Until it does, you won't be added to, or kept in, these teams: " + teamList +
			". You stay a member of the organization."
	case m.InNameGrace():
		intro += fmt.Sprintf(" Fix it by %s to keep your access to these teams: %s.", slackDate(m.NameDeadline), teamList)
	default:
		intro += " Please fix it soon to keep your access to these teams: " + teamList + "."
	}
	blocks := []slack.Block{header("Your GitHub account needs attention"), section(intro)}

	var keys []string
	var name *domain.PolicyViolation
	var auth, signing bool
	for i, v := range m.Violations {
		switch v.Kind {
		case domain.ViolationProhibitedKey:
			keys = append(keys, keyLine(v))
			auth = auth || v.KeyKind == domain.KeyKindAuthentication
			signing = signing || v.KeyKind == domain.KeyKindSigning
		case domain.ViolationName:
			name = &m.Violations[i]
		}
	}
	if len(keys) > 0 {
		blocks = append(blocks, slack.NewDividerBlock())
		blocks = append(blocks, listSections("*Delete these SSH keys*", keys)...)
		blocks = append(blocks, section(fmt.Sprintf("Their type isn't allowed. Delete them in %s, where each key shows its fingerprint.",
			link(s.githubWebURL+"/settings/keys", "your SSH and GPG keys settings"))))
		if steps := s.newKeySteps(n, auth, signing); steps != "" {
			blocks = append(blocks, section("*Create a new SSH key*\n"+steps))
		}
	}
	if name != nil {
		blocks = append(blocks, slack.NewDividerBlock(), section("*Fix your profile name*\n"+s.nameFix(*name, n.NameRequirement)))
	}

	footer := "Accounts are checked at every sync."
	if m.KeptOut {
		footer = "Once your account meets the requirements, you'll be added back to your teams at the next sync."
	}
	blocks = append(blocks, slack.NewContextBlock("", mrkdwn(footer)))
	if s.messages.MemberPolicyFooterNote != "" {
		blocks = append(blocks, slack.NewContextBlock("footer", mrkdwn(s.messages.MemberPolicyFooterNote)))
	}
	return blocks
}

// keyLine identifies a prohibited key as GitHub's settings list it.
func keyLine(v domain.PolicyViolation) string {
	kind := "Authentication key"
	if v.KeyKind == domain.KeyKindSigning {
		kind = "Signing key"
	}
	if v.KeyTitle != "" {
		kind += " *" + Escape(v.KeyTitle) + "*"
	}
	return fmt.Sprintf("• %s `%s` (%s)", kind, Escape(v.KeyFingerprint), Escape(v.KeyType))
}

// newKeySteps says how to create a key of a type the policy allows and
// use it in place of the prohibited ones: to push, when auth is true, and
// to sign commits, when signing is true. It returns "" if the policy
// allows no common type.
func (s *SlackNotifier) newKeySteps(n *domain.PolicyNotice, auth, signing bool) string {
	cmd := keygenCommand(n.SuggestedKeyType)
	if cmd == "" {
		return ""
	}
	if n.Member.Email != "" {
		cmd += fmt.Sprintf(` -C "%s"`, n.Member.Email)
	}
	create := fmt.Sprintf("Create a key of an allowed type with `%s`, and choose a passphrase when it asks.", Escape(cmd))
	if domain.IsSecurityKeyType(n.SuggestedKeyType) {
		create += " This type keeps the key on a hardware security key: plug yours in first, and touch it when asked."
	} else if sk := keygenCommand(n.SecurityKeyType); sk != "" {
		create += fmt.Sprintf(" With a hardware security key, you can use `%s` instead, to keep the key on it.", sk)
	}
	create += " If it asks to overwrite an existing key, answer `y` only if you no longer use that key anywhere."
	pub := "~/.ssh/" + keyFile(n.SuggestedKeyType) + ".pub"
	steps := []string{create, fmt.Sprintf("Copy the public key it saved, which `cat %s` prints.", pub)}

	newKey := link(s.githubWebURL+"/settings/ssh/new", "New SSH key")
	switch {
	case auth && signing:
		steps = append(steps, fmt.Sprintf("Add it in %s with the key type *Authentication Key*, then again with *Signing Key*.", newKey))
	case signing:
		steps = append(steps, fmt.Sprintf("Add it in %s with the key type *Signing Key*.", newKey))
	default:
		steps = append(steps, fmt.Sprintf("Add it in %s with the key type *Authentication Key*.", newKey))
	}
	if auth {
		steps = append(steps, fmt.Sprintf("Check that you can connect: `ssh -T git@%s`. If `~/.ssh/config` names an old key with `IdentityFile`, point it at the new one.",
			Escape(s.sshHost())))
	}
	if signing {
		steps = append(steps, fmt.Sprintf("Sign commits with it: `git config --global gpg.format ssh` and `git config --global user.signingkey %s`.", pub))
	}
	for i := range steps {
		steps[i] = fmt.Sprintf("%d. %s", i+1, steps[i])
	}
	return strings.Join(steps, "\n")
}

// sshHost returns the host members connect to with SSH: that of the GitHub
// web URL.
func (s *SlackNotifier) sshHost() string {
	if u, err := url.Parse(s.githubWebURL); err == nil && u.Hostname() != "" {
		return u.Hostname()
	}
	return "github.com"
}

// keygenCommand returns the ssh-keygen command that creates a key of a
// type, such as "ecdsa-256" or "rsa-4096", or "".
func keygenCommand(keyType string) string {
	switch keyType {
	case "":
		return ""
	case domain.KeyTypeEd25519, domain.KeyTypeEd25519SK, domain.KeyTypeECDSASK:
		return "ssh-keygen -t " + keyType
	}
	if t, bits, ok := strings.Cut(keyType, "-"); ok {
		return fmt.Sprintf("ssh-keygen -t %s -b %s", t, bits)
	}
	return "ssh-keygen -t " + keyType
}

// keyFile returns the file name ssh-keygen saves a private key of a type
// to, such as "id_ecdsa" for "ecdsa-256" or "id_rsa" for "rsa-4096".
func keyFile(keyType string) string {
	t, _, _ := strings.Cut(keyType, "-")
	if domain.IsSecurityKeyType(keyType) {
		t += "_sk"
	}
	return "id_" + t
}

// nameFix says what is wrong with a profile name and how to fix it.
func (s *SlackNotifier) nameFix(v domain.PolicyViolation, requirement string) string {
	var problem string
	switch v.NameProblem {
	case domain.NameMissing:
		problem = "Your GitHub profile has no name."
	case domain.NameIncomplete:
		problem = fmt.Sprintf("Your GitHub profile name, *%s*, has only one name.", Escape(v.Name))
	case domain.NameNoLastName:
		problem = fmt.Sprintf("Your GitHub profile name, *%s*, doesn't include your last name, *%s*.", Escape(v.Name), Escape(v.Expected))
	case domain.NameNoFirstName:
		problem = fmt.Sprintf("Your GitHub profile name, *%s*, doesn't include your first name, *%s*.", Escape(v.Name), Escape(v.Expected))
	}
	settings := link(s.githubWebURL+"/settings/profile", "your public profile settings")
	fix := fmt.Sprintf(" Set it to your first and last name in %s.", settings)
	switch requirement {
	case domain.NameFullName:
		fix += " Your first name can be your nickname in Okta, or a short form of your first name."
	default:
		fix += " Your first name can be the one you go by."
	}
	return problem + fix
}
