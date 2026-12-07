// Package slackapp creates and installs the Slack app from a setup page,
// like the GitHub App installer does for the GitHub App: the page creates
// the app from a manifest, runs Slack's OAuth install, and saves the
// credentials where the installer saves the GitHub App's.
package slackapp

import (
	"encoding/json"
	"strings"
)

// Paths the setup serves, under the service's base path.
const (
	PathSetup         = "/slack/setup"
	PathOAuthInstall  = "/slack/oauth/install"
	PathOAuthCallback = "/slack/oauth/callback"
	// PathCommands is where the application answers the slash command.
	PathCommands = "/slack/commands"
)

// BotScopes are the OAuth scopes the app asks for when it is installed:
// posting messages, also to public channels it hasn't joined, the slash
// command, and finding members by email, to send those who fail the member
// policy a direct message.
var BotScopes = []string{"chat:write", "chat:write.public", "commands", "users:read", "users:read.email"}

// Manifest returns the Slack app manifest for a deployment whose external
// URL, including its base path, is baseURL.
func Manifest(name, command, baseURL string) json.RawMessage {
	base := strings.TrimRight(baseURL, "/")
	manifest := map[string]any{
		"_metadata": map[string]any{"major_version": 2, "minor_version": 1},
		"display_information": map[string]any{
			"name":             name,
			"description":      "Okta team sync, PR compliance, and security alert reports for GitHub.",
			"background_color": "#10203B",
		},
		"features": map[string]any{
			"bot_user": map[string]any{"display_name": name, "always_online": false},
			// direct messages appear in the app's messages tab, which
			// members can read but not reply in
			"app_home": map[string]any{
				"home_tab_enabled":               false,
				"messages_tab_enabled":           true,
				"messages_tab_read_only_enabled": true,
			},
			"slash_commands": []any{map[string]any{
				"command":       command,
				"url":           base + PathCommands,
				"description":   "Resync Okta groups or post the security alerts report now",
				"usage_hint":    "sync | security-alerts | help",
				"should_escape": false,
			}},
		},
		"oauth_config": map[string]any{
			"redirect_urls": []string{base + PathOAuthCallback},
			"scopes":        map[string]any{"bot": BotScopes},
		},
		"settings": map[string]any{
			"org_deploy_enabled":     false,
			"socket_mode_enabled":    false,
			"token_rotation_enabled": false,
		},
	}
	raw, _ := json.Marshal(manifest)
	return raw
}
