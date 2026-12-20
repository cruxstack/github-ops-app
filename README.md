# github-ops-app

A GitHub App, run as an HTTP server, a container, or an AWS Lambda function,
that syncs Okta groups to GitHub teams and reports pull requests merged without
meeting their branch's requirements and stale security alerts to Slack.

## Features

- Sync Okta group members to GitHub teams, by group name or pattern
- Keep members out of synced teams until their SSH keys and name meet a policy
- Report organization members who are in no synced team
- Report PRs merged without the reviews and checks their branch requires
- Report stale Dependabot, code scanning and secret scanning alerts
- Post reports after every run, or only on change and once a day
- Resync or post the alerts report on demand with a Slack slash command
- Create the GitHub App and the Slack app from optional setup pages

## How it works

GitHub sends webhooks to `/webhooks`. A scheduler, such as a Kubernetes
CronJob or EventBridge, runs the Okta sync and the security alerts report.
Each feature is optional and posts its report to Slack.

- **Okta sync**: runs on the schedule, from the slash command, or when a
  person (not a bot) changes a team a rule manages. It reads the Okta groups
  each rule matches, derives each group's team, creating it if allowed,
  checks members against the [member policy](#member-policy), adds and
  removes team members to match, and reports the changes, errors, and
  orphaned users.
- **PR compliance**: on a `pull_request` webhook for a PR merged into a
  monitored branch, it compares the PR's approving reviews and its head
  commit's status checks with what branch protection and rulesets require,
  and reports the PR if it fell short, with the merger's role when that
  explains the bypass.
- **Security alerts**: reads every open Dependabot, code scanning, and secret
  scanning alert in the organization, keeps those older than the minimum age
  at or above the minimum severity, and reports them by repository.

A reviewer counts once, by their latest review that approved, requested
changes, or was dismissed. Check runs that succeed, are neutral, or are
skipped pass, as on GitHub. Code scanning alerts use their security severity,
or for rules without one, `error` as high, `warning` as medium, and `note` as
low. Secret scanning alerts count as high. Alerts in archived repositories
are left out, and the report says how many.

The sync report keeps its message short: totals, the teams that changed, and
any errors. A reply in its thread lists who was added and removed, who fails
the member policy, the unchanged teams, and the members who were skipped.

A sync requested while one is running does not run concurrently; the running
sync runs once more when it finishes. The server answers webhooks at once
(`202`) and syncs afterwards, since GitHub waits only 10 seconds; Lambda syncs
before it answers.

## Usage

You need a GitHub App ([setup guide](docs/github-app-setup.md)), or let the
built-in installer create one.

### Terraform

[terraform-aws-github-ops-app](https://github.com/cruxstack/terraform-aws-github-ops-app)
deploys it to AWS Lambda behind API Gateway, with EventBridge schedules and
secrets in SSM:

```hcl
module "github_ops_app" {
  source = "github.com/cruxstack/terraform-aws-github-ops-app?ref=v2.x.x"

  name = "github-ops"

  github_app_config = {
    org         = "acme"
    app_id      = "123456"
    private_key = var.github_app_private_key
  }
}
```

### HTTP server or container

```bash
cp .env.example .env   # then edit it
make run               # or: make up, to run in docker compose
```

Or build the binary or image:

```bash
make build   # dist/github-ops-app
make image   # github-ops-app:dev
```

Prebuilt Linux binaries for the server and the Lambda function are attached
to each [release](https://github.com/cruxstack/github-ops-app/releases).

On shutdown the server lets running syncs finish, for up to 10 minutes. Give
it a grace period that long, such as Kubernetes'
`terminationGracePeriodSeconds: 630`, or a sync may stop partway and finish on
the next run.

Schedule the Okta sync and security alerts report by calling the scheduled
endpoints with the admin token:

```bash
curl -X POST -H "Authorization: Bearer $APP_ADMIN_TOKEN" \
  https://github-ops.example.com/scheduled/okta-sync
```

### AWS Lambda

```bash
make build-lambda   # dist/bootstrap, for the provided.al2023 runtime
```

API Gateway delivers webhooks and EventBridge runs the scheduled actions. See
[cmd/lambda/README.md](cmd/lambda/README.md) to set it up by hand.

## Configuration

See [`.env.example`](.env.example) for a complete example. The configuration
is validated at startup: an invalid value, or a partly configured feature, is
an error, and every problem is reported at once.

Any `APP_` value may be an AWS SSM Parameter Store ARN, which is replaced by
the parameter's decrypted value. The role needs `ssm:GetParameter`, and
`kms:Decrypt` for a customer managed key.

```bash
APP_GITHUB_WEBHOOK_SECRET=arn:aws:ssm:us-east-1:123456789012:parameter/github-ops-app/webhook-secret
```

### GitHub App (required)

| Variable                          | Description                                        |
| --------------------------------- | -------------------------------------------------- |
| `APP_GITHUB_ORG`                  | Organization the app manages                       |
| `APP_GITHUB_APP_ID`               | GitHub App ID                                      |
| `APP_GITHUB_APP_PRIVATE_KEY`      | Private key (PEM; `\n` escapes are accepted)       |
| `APP_GITHUB_APP_PRIVATE_KEY_PATH` | Or a path to the private key file                  |
| `APP_GITHUB_WEBHOOK_SECRET`       | Webhook secret                                     |
| `APP_GITHUB_INSTALLATION_ID`      | Installation ID; looked up from the org when unset |
| `APP_GITHUB_BASE_URL`             | API URL for GitHub Enterprise Server               |

### GitHub App installer (optional)

With the installer enabled, the service starts without GitHub App credentials
and serves `/setup`, which creates the app from a manifest with the right
permissions and saves its credentials. The service then loads them without a
restart. See [GitHub App setup](docs/github-app-setup.md#option-a-installer).
These settings use the names of
[github-app-setup-go](https://github.com/cruxstack/github-app-setup-go).

| Variable                       | Description                                          |
| ------------------------------ | ---------------------------------------------------- |
| `GITHUB_APP_INSTALLER_ENABLED` | `true` to serve the installer                        |
| `STORAGE_MODE`                 | `envfile` (default) or `aws-ssm`                     |
| `STORAGE_DIR`                  | Env file the `envfile` mode writes (`./.env`)        |
| `AWS_SSM_PARAMETER_PREFIX`     | Parameter path prefix for `aws-ssm`                  |
| `AWS_SSM_KMS_KEY_ID`           | KMS key for `aws-ssm` (default: AWS managed key)     |
| `APP_PUBLIC_URL`               | External URL of the service, including the base path |

### Okta sync (optional)

Setting any of these enables the sync and requires the domain, client ID,
private key, and rules.

| Variable                               | Description                                          |
| -------------------------------------- | ---------------------------------------------------- |
| `APP_OKTA_DOMAIN`                      | Okta domain, such as `acme.okta.com`                 |
| `APP_OKTA_CLIENT_ID`                   | OAuth 2.0 client ID                                  |
| `APP_OKTA_PRIVATE_KEY`                 | Private key (PEM, PKCS#1 or PKCS#8)                  |
| `APP_OKTA_PRIVATE_KEY_PATH`            | Or a path to the private key file                    |
| `APP_OKTA_PRIVATE_KEY_ID`              | Key ID (`kid`) registered with the OAuth app         |
| `APP_OKTA_SCOPES`                      | Scopes (default: `okta.groups.read,okta.users.read`) |
| `APP_OKTA_GITHUB_USER_FIELD`           | Profile attribute with the GitHub username           |
| `APP_OKTA_SYNC_RULES`                  | JSON array of rules (see [below](#okta-sync-rules))  |
| `APP_OKTA_SYNC_SAFETY_THRESHOLD`       | Max share of a team to remove (default: `0.5`)       |
| `APP_OKTA_ORPHANED_USER_NOTIFICATIONS` | Report orphaned users (default: `true`)              |

`APP_OKTA_GITHUB_USER_FIELD` defaults to `githubUsername`. See
[Okta setup](docs/okta-setup.md) to create the Okta app.

### Member policy (optional)

Requires Okta sync, which enforces it. See [Member policy](#member-policy).

| Variable                                 | Description                                                    |
| ---------------------------------------- | -------------------------------------------------------------- |
| `APP_MEMBER_POLICY_PROHIBITED_KEY_TYPES` | SSH key types members may not have, such as `ed25519,rsa-2048` |
| `APP_MEMBER_POLICY_NAME`                 | `off` (default), `present`, `last-name`, or `full-name`        |
| `APP_MEMBER_POLICY_NAME_GRACE_DAYS`      | Days members keep their teams to fix their name (`0`)          |
| `APP_MEMBER_POLICY_ENFORCE`              | `false` to report members without removing them (`true`)       |
| `APP_MEMBER_POLICY_NOTIFY_MEMBERS`       | `false` to not send them Slack direct messages (`true`)        |

### PR compliance (optional)

| Variable                    | Description                                                 |
| --------------------------- | ----------------------------------------------------------- |
| `APP_PR_COMPLIANCE_ENABLED` | `true` to check merged PRs                                  |
| `APP_PR_MONITORED_BRANCHES` | Branches or globs, such as `main,release/*` (`main,master`) |

### Security alerts (optional)

| Variable                                     | Description                                                       |
| -------------------------------------------- | ----------------------------------------------------------------- |
| `APP_SECURITY_ALERTS_ENABLED`                | `true` to enable the report                                       |
| `APP_SECURITY_ALERTS_MIN_AGE_DAYS`           | Minimum alert age in days (default: `30`)                         |
| `APP_SECURITY_ALERTS_MIN_SEVERITY`           | `critical`, `high` (default), `medium`, or `low`                  |
| `APP_SECURITY_ALERTS_INCLUDE_ARCHIVED_REPOS` | `true` to also report alerts in archived repos (default: `false`) |

### Slack (optional)

The token and channel are required together. The signing secret turns on the
slash command, whose actions only the allowed users may run. See
[Slack setup](docs/slack-setup.md).

| Variable                              | Description                                  |
| ------------------------------------- | -------------------------------------------- |
| `APP_SLACK_TOKEN`                     | Bot token (`xoxb-...`)                       |
| `APP_SLACK_CHANNEL`                   | Default channel ID                           |
| `APP_SLACK_CHANNEL_PR_BYPASS`         | Channel for PR bypass reports                |
| `APP_SLACK_CHANNEL_OKTA_SYNC`         | Channel for sync reports                     |
| `APP_SLACK_CHANNEL_ORPHANED_USERS`    | Channel for orphaned user reports            |
| `APP_SLACK_CHANNEL_SECURITY_ALERTS`   | Channel for security alert reports           |
| `APP_SLACK_FOOTER_NOTE_PR_BYPASS`     | Footer for PR bypass reports, in mrkdwn      |
| `APP_SLACK_FOOTER_NOTE_MEMBER_POLICY` | Footer for member policy messages, in mrkdwn |
| `APP_SLACK_SIGNING_SECRET`            | Signing secret; turns on the slash command   |
| `APP_SLACK_COMMAND_ALLOWED_USERS`     | Slack user IDs that may run its actions      |
| `APP_SLACK_COMMAND`                   | Slash command (default: `/github-ops`)       |
| `APP_SLACK_APP_NAME`                  | App name the setup gives it (`GitHub Ops`)   |
| `APP_SLACK_SETUP_ENABLED`             | `true` to serve `/slack/setup`               |

The setup page creates the Slack app from a manifest, installs it, and saves
the token and signing secret where the GitHub App installer saves its
credentials (`STORAGE_MODE`), then loads them without a restart. While it is
enabled, Slack stays off instead of failing until the token and channel are
set.

### Reports (optional)

| Variable                | Description                                             |
| ----------------------- | ------------------------------------------------------- |
| `APP_REPORT_REPEAT`     | `every-run` (default) or `daily`                        |
| `APP_REPORT_DAILY_TIME` | When the day's unchanged reports are due (`09:00`)      |
| `APP_REPORT_TIMEZONE`   | Time zone of the daily time (default: `UTC`)            |
| `APP_STATE_SSM_PREFIX`  | SSM path for report state, such as `/github-ops/state/` |
| `APP_STATE_FILE`        | Or a file for report state (server only)                |

Daily reports, member policy messages, and name grace periods keep state. In
Lambda they need `APP_STATE_SSM_PREFIX`, and the role needs `ssm:GetParameter`
and `ssm:PutParameter` on it. The server keeps state in memory unless a file
or prefix is set, so a restart begins grace periods again.

### Service

| Variable          | Description                                            |
| ----------------- | ------------------------------------------------------ |
| `APP_ADMIN_TOKEN` | Token for the admin endpoints, at least 16 characters  |
| `APP_LOG_LEVEL`   | `debug`, `info` (default), `warn`, or `error`          |
| `APP_LISTEN_ADDR` | Server address (default: `:8080`)                      |
| `APP_BASE_PATH`   | Path every route is served under, such as an API stage |

## Endpoints

Every route is served under `APP_BASE_PATH`, if set.

| Method | Path                         | Auth            | Description                         |
| ------ | ---------------------------- | --------------- | ----------------------------------- |
| POST   | `/webhooks`                  | Signature       | GitHub webhooks                     |
| GET    | `/healthz`                   | None            | Liveness; always `200`              |
| GET    | `/readyz`                    | None            | `200` once the configuration loads  |
| POST   | `/scheduled/okta-sync`       | Admin token     | Sync Okta groups to teams           |
| POST   | `/scheduled/security-alerts` | Admin token     | Report stale security alerts        |
| POST   | `/scheduled/slack-test`      | Admin token     | Send a sample of every notification |
| GET    | `/server/status`             | Admin token     | Status and enabled features         |
| GET    | `/server/config`             | Admin token     | Configuration, secrets redacted     |
| GET    | `/setup`                     | None            | GitHub App installer, when enabled  |
| POST   | `/slack/commands`            | Slack signature | The slash command, when enabled     |
| GET    | `/slack/setup`               | None            | Slack app setup, when enabled       |

Webhooks must carry a valid `X-Hub-Signature-256`; there is no unsigned mode.
Slash commands must carry a valid `X-Slack-Signature` signed in the last five
minutes. The admin endpoints require `Authorization: Bearer <APP_ADMIN_TOKEN>`
and are disabled when no admin token is set. Webhooks from organizations other
than `APP_GITHUB_ORG` are ignored.

## Okta sync rules

Each rule maps one Okta group, by name, or every group matching a pattern, to
a GitHub team:

```json
[
  {
    "name": "engineering-teams",
    "okta_group_pattern": "^github-eng-.*",
    "strip_prefix": "github-eng-",
    "github_team_prefix": "eng-",
    "create_team_if_missing": true
  },
  {
    "name": "platform-team",
    "okta_group_name": "Platform Engineers",
    "github_team_name": "platform",
    "team_privacy": "secret"
  }
]
```

| Field                    | Description                                                          |
| ------------------------ | -------------------------------------------------------------------- |
| `name`                   | Name used in reports                                                 |
| `enabled`                | `false` to skip the rule (default: `true`)                           |
| `okta_group_name`        | Exact name of one Okta group                                         |
| `okta_group_pattern`     | Regular expression matching Okta group names                         |
| `github_team_name`       | Team name, for `okta_group_name` rules                               |
| `strip_prefix`           | Prefix removed from the group name to derive the team name           |
| `github_team_prefix`     | Prefix added to the derived team name                                |
| `sync_members`           | `false` to only create the team (default: `true`)                    |
| `create_team_if_missing` | Create missing teams; otherwise they are reported (default: `false`) |
| `team_privacy`           | `closed` (default) or `secret`, for created teams                    |

A rule sets exactly one of `okta_group_name` and `okta_group_pattern`. Unknown
fields are rejected, so a misspelled field is an error instead of being
ignored.

The sync guards against removing people by mistake:

- Only members who can sign in to Okta are synced: `ACTIVE`,
  `PASSWORD_EXPIRED`, `LOCKED_OUT`, and `RECOVERY`, so an expired password
  does not remove anyone. Suspended and deprovisioned users are removed.
- No one is removed from a team if more than the safety threshold of its
  members would be, which guards against an empty or partial group from Okta.
- Users who are not organization members are never removed.
- Members of a team's child teams are never removed from the parent team,
  where GitHub also lists them.
- A group whose members cannot be read from Okta is reported and not synced.
- Two groups that map to the same team in one run are reported; only the
  first is synced, so they cannot remove each other's members.
- Okta usernames are validated as GitHub logins before they are used.

Orphaned user detection is skipped when a rule's team could not be found,
since its members would otherwise be reported as orphaned.

## Member policy

A member policy sets what group members' GitHub accounts must meet to be
synced to teams:

- **SSH keys**: `APP_MEMBER_POLICY_PROHIBITED_KEY_TYPES` lists key types,
  checked against both the authentication keys members push with and the
  signing keys they sign commits with. The types are those of `ssh-keygen -t`:
  `dsa`, `rsa`, `ecdsa`, `ecdsa-sk`, `ed25519`, and `ed25519-sk`. A size
  limits a type to keys of that size or smaller: `rsa-2048` prohibits RSA
  keys of 2048 bits or fewer, and `ecdsa-256` the P-256 curve. A member
  without keys complies. GPG keys aren't checked.
- **Profile name**: `APP_MEMBER_POLICY_NAME` sets what the name on the
  member's GitHub profile must have:

  | Value       | The profile name must have                       |
  | ----------- | ------------------------------------------------ |
  | `present`   | Two or more words, for a first and a last name   |
  | `last-name` | Two or more words, among them the Okta last name |
  | `full-name` | The Okta first name, or nickname, and last name  |

  Comparisons ignore case, accents, punctuation, word order, and extra
  words, so `GARCÍA, Pepe (he/him)` has the last name `Garcia`. A last name
  of several words matches on any of them, apart from particles such as
  `de`. Use `last-name` when people go by a first name other than the one in
  Okta. `full-name` accepts the Okta nickname too, and a short form of
  three letters or more, such as `Chris` for `Christopher`, either way
  round.

Members who fail the policy are kept out of every synced team, so they are
removed from teams they are in, and added back at the first sync after they
fix their account. They stay in the organization and in teams no rule syncs,
and are left out of the orphaned user report. With
`APP_MEMBER_POLICY_ENFORCE=false`, they are only reported, which helps to
roll out a policy. Removals still count toward the safety threshold. A member
whose account can't be read is synced as usual and reported as an error, so a
failing API never removes anyone.

`APP_MEMBER_POLICY_NAME_GRACE_DAYS` gives members whose only problem is their
profile name that many days to fix it before they are kept out of their
teams. A grace period begins at the first sync that finds the name failing
and ends at midnight UTC after the whole days set. Fixing the name ends it,
so failing again later begins a new one. Keys get no grace period.

With Slack configured, each member who fails the policy gets a direct message
with what to fix and, with a grace period, by when. For keys, it lists the
ones to delete, by fingerprint, and the steps to create and use a key of an
allowed type. It suggests `rsa-4096`, or, when the policy prohibits it,
`ecdsa-256`, then `ecdsa-384` or `ecdsa-521`, and offers `ecdsa-sk` on a
hardware security key. It never suggests `ed25519` or `ed25519-sk`. Members
are found in Slack by their Okta email, which needs the `users:read` and
`users:read.email` scopes. A member is told again only when what they must
fix changes, when their grace period ends, or when they comply and later fail
again. The app reads up to three public GitHub endpoints per member each
sync, so it needs no extra GitHub permission.

## Reports

The Okta sync, orphaned users, and security alerts reports post after every
run by default. With `APP_REPORT_REPEAT=daily`, run the checks as often as
you like, such as hourly; a report posts when:

- the run added or removed team members;
- it differs from the one last posted, such as a new alert, a newly orphaned
  user, or a team that started or stopped failing; or
- it hasn't posted since the day's `APP_REPORT_DAILY_TIME`, at the first run
  on or after it.

Alert ages and error messages don't count as changes. A report with nothing
in it, such as no stale alerts, never posts, but is remembered, so the report
posts again when something comes back. A run someone asked for with the slash
command always posts.

## Slash command

`/github-ops sync` runs the Okta sync now and `/github-ops security-alerts`
posts the security alerts report now. Each answers at once, runs afterwards,
posts its report to the usual channel, and then replies to who asked with a
summary. Anyone can run `/github-ops help`; only the users in
`APP_SLACK_COMMAND_ALLOWED_USERS` may run the rest. In Lambda, the job runs
in an asynchronous invocation of the function, so its role needs
`lambda:InvokeFunction` on itself.

## Troubleshooting

- `401` on webhooks: `APP_GITHUB_WEBHOOK_SECRET` doesn't match the app's
  webhook secret.
- `503 service not configured`: the configuration did not load; the logs list
  every problem. With the installer enabled, finish the setup at `/setup`.
- `403` from GitHub when checking a PR: the app lacks a permission, such as
  Administration: read for branch protection. See the
  [permissions](docs/github-app-setup.md#permissions).
- Group not found from Okta: check the domain, scopes, and the group name.
- No Slack messages: check the token has `chat:write` and the bot is in the
  channel, or add `chat:write.public`. With `APP_REPORT_REPEAT=daily`, an
  unchanged report posts once a day.
- Members not sent member policy messages: the logs say why. A
  `missing_scope` error means the Slack app must be reinstalled to get
  `users:read.email`.
- Slash command fails with `dispatch_failed`: Slack can't reach
  `/slack/commands`, or `APP_SLACK_SIGNING_SECRET` is wrong or unset; the
  service logs rejected signatures.
- "You aren't allowed to run": add the Slack user ID from the reply to
  `APP_SLACK_COMMAND_ALLOWED_USERS`.

Upgrading from v0? See [Upgrading to v1](docs/upgrading-to-v1.md).

## Development

Requires Go 1.27 or later.

```bash
make help       # list targets
make test       # all tests, with the race detector
make test-e2e   # the scenarios in fixtures/scenarios.json against mock APIs
make lint       # golangci-lint
make vuln       # govulncheck
make check      # everything CI runs
```

The end-to-end tests run the real service against mock GitHub, Okta, and
Slack APIs. Add a scenario to [fixtures/scenarios.json](fixtures/scenarios.json)
to cover a new behavior. `make sample` calls the live APIs with your `.env`.

## License

Apache-2.0. See [LICENSE](LICENSE).
