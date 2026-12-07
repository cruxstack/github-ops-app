# Slack Setup

This guide sets up the Slack app that posts github-ops-app's reports and
answers its slash command. The service can create and install the app itself
from a setup page (Option A), or you can create it by hand (Option B).

## Prerequisites

- A Slack workspace where you may create apps, or can request approval
- The channels the reports should go to
- For the slash command and the setup page, an HTTPS URL Slack can reach, such
  as an API Gateway endpoint

## Option A: Setup Page

The setup page works like the [GitHub App installer](github-app-setup.md): it
creates the app from this deployment's manifest, with the slash command, its
URLs, and the icon filled in, runs Slack's install, and saves the credentials
where the installer saves the GitHub App's.

1. Configure the service:

   ```bash
   APP_SLACK_SETUP_ENABLED=true
   APP_SLACK_CHANNEL=C01ABC2DEFG
   # the external url of the service, including APP_BASE_PATH
   APP_PUBLIC_URL=https://github-ops.example.com
   # where the credentials are saved: envfile (default) or aws-ssm
   STORAGE_MODE=envfile
   STORAGE_DIR=./.env
   ```

   With `STORAGE_MODE=aws-ssm`, also set `AWS_SSM_PARAMETER_PREFIX`, and set
   `APP_SLACK_TOKEN` and `APP_SLACK_SIGNING_SECRET` to the ARNs of the
   parameters the setup will create under that prefix, such as
   `arn:aws:ssm:us-east-1:123456789012:parameter/github-ops-app/APP_SLACK_TOKEN`.
   Until the setup saves them, Slack stays off instead of failing. The role
   needs `ssm:PutParameter` on the prefix while the setup is enabled.

2. Visit `https://github-ops.example.com/slack/setup`.

3. Create the app, either way:
   - **With a configuration token**: on
     [api.slack.com/apps](https://api.slack.com/apps), under **Your App
     Configuration Tokens**, generate a token for the workspace and paste its
     access token (`xoxe.xoxp-...`). The page creates the app and sets its
     icon. The token is used once and not saved.
   - **By hand**: open Slack with the page's manifest, create the app, and
     paste its Client ID, Client Secret, and Signing Secret into the page.

4. Click **Install to Slack**, check the workspace, and click **Allow**.
   Slack sends you back to the page, the service loads the new token, and the
   page shows your Slack user ID.

5. Finish:
   - Add the user IDs that may run `/github-ops sync` to
     `APP_SLACK_COMMAND_ALLOWED_USERS`.
   - Invite the app to private channels: `/invite @GitHub Ops`.
   - Set `APP_SLACK_SETUP_ENABLED=false` and redeploy.

Once the app is installed, the page refuses to replace its credentials or
install it into another workspace. Still, anyone who can reach the page before
then can create and install their own app, so only enable it while you set
the app up. In Lambda, other running instances load the token when they
restart, such as after the redeploy.

## Option B: By Hand

### 1. Create the App

1. Go to [api.slack.com/apps](https://api.slack.com/apps) and click
   **Create New App**, then **From an app manifest**.
2. Choose the workspace and paste
   [`assets/slack/manifest.json`](../assets/slack/manifest.json), with
   `github-ops.example.com` replaced by your service's host and base path.
   Leave out `features.slash_commands`, the `commands` scope, and
   `redirect_urls` if you don't want the slash command.
3. Click **Create**.
4. Under **Basic Information**, in **Display Information**, add
   [`assets/icon.png`](../assets/icon.png) as the app icon, the icon the
   GitHub App uses too.

To add the slash command to an app you already have, add to its manifest, under
**App Manifest**, the `slash_commands` entry and the `commands` scope from
[`assets/slack/manifest.json`](../assets/slack/manifest.json), then reinstall
the app.

### 2. Install It and Copy the Credentials

1. Under **OAuth & Permissions**, click **Install to Workspace** and
   **Allow**. If your workspace needs approval, request it and install once an
   admin approves.
2. Copy the **Bot User OAuth Token** (`xoxb-...`); this is `APP_SLACK_TOKEN`.
3. For the slash command, copy the **Signing Secret** from **Basic
   Information**, under **App Credentials**; this is
   `APP_SLACK_SIGNING_SECRET`.

The app needs these scopes and no others:

| Scope               | Purpose                                            |
| ------------------- | -------------------------------------------------- |
| `chat:write`        | Post messages to channels the bot is a member of   |
| `chat:write.public` | Post to public channels without joining            |
| `commands`          | The slash command                                  |
| `users:read`        | Find members to message about the member policy    |
| `users:read.email`  | Find those members by the email they have in Okta  |

Leave out `chat:write.public` to limit the app to channels it is invited to,
and the `users:` scopes if you don't use a
[member policy](../README.md#member-policy).

### 3. Configure the Service

```bash
APP_SLACK_TOKEN=xoxb-1234567890-...
APP_SLACK_CHANNEL=C01ABC2DEFG

# optional: per-report channels, each falling back to APP_SLACK_CHANNEL
APP_SLACK_CHANNEL_PR_BYPASS=C01234ABCDE
APP_SLACK_CHANNEL_OKTA_SYNC=C01234ABCDE
APP_SLACK_CHANNEL_ORPHANED_USERS=C01234ABCDE
APP_SLACK_CHANNEL_SECURITY_ALERTS=C01234ABCDE

# optional: the slash command
APP_SLACK_SIGNING_SECRET=0123456789abcdef0123456789abcdef
APP_SLACK_COMMAND_ALLOWED_USERS=U01ABC2DEFG,U04HIJ5KLMN
```

For AWS deployments, use SSM parameters:

```bash
APP_SLACK_TOKEN=arn:aws:ssm:us-east-1:123456789012:parameter/github-ops-app/slack-token
```

## Finding IDs

### Channel IDs

`APP_SLACK_CHANNEL` takes a channel ID, not a name. In Slack, open the channel
details: the ID, such as `C01ABC2DEFG`, is at the bottom. A channel's link also
ends with it: `https://workspace.slack.com/archives/C01ABC2DEFG`.

### User IDs

`APP_SLACK_COMMAND_ALLOWED_USERS` takes user IDs, such as `U01ABC2DEFG`. Open
a person's profile, click the **⋮** menu, and choose **Copy member ID**. When
someone not on the list runs a command, the reply shows their ID too.

## Private Channels

Invite the bot to private channels it posts in: type `/invite @GitHub Ops` in
the channel, or use the channel's **Integrations** tab. Public channels work
without an invitation through `chat:write.public`.

## Member Policy Messages

With a [member policy](../README.md#member-policy), the app sends each member
who fails it a direct message, which arrives in the app's **Messages** tab.
The manifest turns that tab on and stops members from writing in it, since
the app doesn't read replies. Point members to a place to ask questions with
`APP_SLACK_FOOTER_NOTE_MEMBER_POLICY`, such as
`Questions? Ask in <#C01234ABCDE>.`

An app created before the member policy lacks the `users:read` and
`users:read.email` scopes. Add them under **OAuth & Permissions**, or update
the manifest from
[`assets/slack/manifest.json`](../assets/slack/manifest.json), then reinstall
the app to the workspace.

## Slash Command

| Command                       | Who           | Does                                                |
| ----------------------------- | ------------- | --------------------------------------------------- |
| `/github-ops sync`            | Allowed users | Syncs Okta groups to GitHub teams and posts results |
| `/github-ops security-alerts` | Allowed users | Posts the security alerts report                    |
| `/github-ops help`            | Anyone        | Lists the commands                                  |

The command answers at once, only to who ran it, runs the job afterwards,
posts the report to its usual channel even if it hasn't changed, and replies
with a summary when it's done. Rename the command with `APP_SLACK_COMMAND`, in
the service and the app's manifest.

## Verification

Send a sample of every notification from the running service:

```bash
curl -X POST -H "Authorization: Bearer $APP_ADMIN_TOKEN" \
  https://github-ops.example.com/scheduled/slack-test
```

Then run `/github-ops help` in Slack.

## Notification Types

| Event                  | Description                                         |
| ---------------------- | --------------------------------------------------- |
| PR Compliance Alert    | PR merged without meeting its branch's requirements |
| Okta Sync Report       | Team membership changes, errors, and skipped users  |
| Orphaned Users Alert   | Org members not in any synced teams                 |
| Security Alerts Report | Stale security alerts, and sources that failed      |

Text from GitHub and Okta, such as PR titles and group names, is escaped, so
it can't mention channels or add links. Long reports are cut to fit Slack's
message limits; the logs have the full report.

To check often without a message every time, set `APP_REPORT_REPEAT=daily`:
the reports then post when they change, and otherwise once a day. See
[Reports](../README.md#reports).

## Troubleshooting

### "not_in_channel" error

- The bot needs to be in the channel to post
- For private channels: `/invite @GitHub Ops`
- For public channels: check the app has the `chat:write.public` scope

### "invalid_auth" error

- The token may be expired or revoked

### The slash command fails with "dispatch_failed"

- Slack couldn't reach `https://YOUR_HOST/slack/commands`: check the command's
  request URL in the app's settings
- `APP_SLACK_SIGNING_SECRET` is unset, so the service answers `404`, or wrong,
  so it answers `401` and logs the rejected request
