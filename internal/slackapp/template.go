package slackapp

import "html/template"

var setupTemplate = template.Must(template.New("setup").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Set up {{.AppName}} for Slack</title>
<style>
:root { --bg:#f5f6f8; --card:#fff; --fg:#16191d; --muted:#5e6672; --line:#dfe3e8; --accent:#10203b; --on-accent:#fff; --ok:#1f8a5b; --bad:#c62f4f; }
@media (prefers-color-scheme: dark) { :root { --bg:#0f1115; --card:#181b21; --fg:#e6e8eb; --muted:#9aa2ad; --line:#2c3138; --accent:#7fa7e8; --on-accent:#0f1115; --ok:#45c08a; --bad:#f2647f; } }
* { box-sizing: border-box; }
body { margin:0; background:var(--bg); color:var(--fg); font:15px/1.55 -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif; padding:40px 16px; }
main { max-width:640px; margin:0 auto; display:grid; gap:20px; }
h1 { font-size:24px; margin:0; }
h2 { font-size:17px; margin:0 0 6px; }
h3 { font-size:15px; margin:0; display:flex; gap:8px; align-items:center; }
p { margin:0; }
a { color:var(--accent); }
form { display:grid; gap:12px; }
.muted { color:var(--muted); }
.steps { display:flex; gap:8px; flex-wrap:wrap; font-size:13px; }
.steps span { border:1px solid var(--line); border-radius:999px; padding:2px 10px; color:var(--muted); }
.steps .done { color:var(--ok); border-color:var(--ok); }
.steps .now { color:var(--fg); border-color:var(--fg); font-weight:600; }
.card { background:var(--card); border:1px solid var(--line); border-radius:10px; padding:20px; display:grid; gap:14px; }
.option { display:grid; gap:12px; padding:14px; border:1px solid var(--line); border-radius:8px; }
label { display:grid; gap:4px; font-weight:600; font-size:14px; }
input { font:inherit; padding:8px 10px; border:1px solid var(--line); border-radius:6px; background:var(--bg); color:var(--fg); width:100%; }
button, a.button { font:inherit; font-weight:600; border:0; border-radius:6px; padding:9px 16px; background:var(--accent); color:var(--on-accent); cursor:pointer; text-decoration:none; display:inline-block; justify-self:start; }
a.button.secondary { background:transparent; color:var(--fg); border:1px solid var(--line); }
details { display:grid; gap:12px; }
details summary { cursor:pointer; font-weight:600; }
.notice { border-left:4px solid var(--ok); padding:10px 14px; background:var(--card); border-radius:6px; }
.error { border-left:4px solid var(--bad); padding:10px 14px; background:var(--card); border-radius:6px; }
.tag { font-size:12px; font-weight:600; color:var(--ok); border:1px solid var(--ok); border-radius:999px; padding:0 8px; }
.hint { font-size:13px; color:var(--muted); }
.icon-preview { width:56px; height:56px; border-radius:12px; margin-top:6px; }
pre { overflow-x:auto; background:var(--bg); border:1px solid var(--line); border-radius:6px; padding:10px; font-size:12px; }
ol { margin:0; padding-left:20px; display:grid; gap:6px; }
code { font-size:13px; overflow-wrap:anywhere; }
</style>
</head>
<body>
<main>
  <header>
    <h1>Set up {{.AppName}} for Slack</h1>
    <p class="muted">This page creates the Slack app for this deployment and saves its credentials where the GitHub App installer saves its own. Nothing is stored in your browser.</p>
  </header>
  <div class="steps">
    <span class="{{if .Status.HasApp}}done{{else}}now{{end}}">1 · Create the app</span>
    <span class="{{if .Status.Installed}}done{{else if .Status.HasApp}}now{{end}}">2 · Install it</span>
    <span class="{{if .Status.Installed}}now{{end}}">3 · Finish</span>
  </div>
  {{if .Notice}}<div class="notice">{{.Notice}}</div>{{end}}
  {{if .Error}}<div class="error">{{.Error}}</div>{{end}}

  {{if not .Status.HasApp}}
  <section class="card">
    <h2>Create the app</h2>
    <p>Do this in the Slack workspace the bot should post in, with an account that may create apps there. Both ways below make the same app from this deployment's manifest.</p>
    <div class="option">
      <h3>Let this page create it <span class="tag">fastest</span></h3>
      <ol>
        <li>Open <a href="https://api.slack.com/apps" target="_blank" rel="noopener">api.slack.com/apps</a> in a new tab.</li>
        <li>Below your list of apps, find <b>Your App Configuration Tokens</b> and click <b>Generate Token</b>.</li>
        <li>Choose the workspace and generate the token.</li>
        <li>Copy the <b>access token</b> (it starts with <code>xoxe.xoxp-</code>), not the refresh token, and paste it here. The page creates the app with its icon and every URL filled in.</li>
      </ol>
      <form method="post" action="{{.FormAction}}">
        <input type="hidden" name="csrf" value="{{.CSRF}}">
        <input type="hidden" name="action" value="create">
        <label for="config_token">Access token
          <input id="config_token" name="config_token" type="password" autocomplete="off" required placeholder="xoxe.xoxp-…">
        </label>
        <p><button type="submit">Create the Slack app</button></p>
      </form>
      <p class="hint">The token is used once, right now, and isn't saved; it expires by itself after 12 hours.</p>
    </div>
    <details>
      <summary>Can't generate a token? Create the app yourself instead</summary>
      <ol>
        <li><a class="button secondary" href="{{.ManifestURL}}" target="_blank" rel="noopener">Open Slack with this app's manifest</a><br><span class="hint">Slack's <b>Create an app</b> page opens in a new tab with everything filled in.</span></li>
        <li>Choose the workspace, click <b>Next</b>, check the summary, and click <b>Create</b>.</li>
        <li>On the new app's <b>Basic Information</b> page, under <b>App Credentials</b>, copy the <b>Client ID</b>. Click <b>Show</b> next to <b>Client Secret</b> and <b>Signing Secret</b> and copy those too.</li>
        {{if .IconURL}}<li>On the same page, under <b>Display Information</b>, add the app icon. <a href="{{.IconURL}}" download="github-ops-app-icon.png">Download the icon</a>.<br><img class="icon-preview" src="{{.IconURL}}" alt="The app icon" width="56" height="56"></li>{{end}}
        <li>Paste all three here and click <b>Save credentials</b>.</li>
      </ol>
      <form method="post" action="{{.FormAction}}">
        <input type="hidden" name="csrf" value="{{.CSRF}}">
        <input type="hidden" name="action" value="credentials">
        <label for="client_id">Client ID <input id="client_id" name="client_id" autocomplete="off" required placeholder="1234567890.1234567890"></label>
        <label for="client_secret">Client Secret <input id="client_secret" name="client_secret" type="password" autocomplete="off" required></label>
        <label for="signing_secret">Signing Secret <input id="signing_secret" name="signing_secret" type="password" autocomplete="off" required></label>
        <p><button type="submit">Save credentials</button></p>
      </form>
    </details>
    <details>
      <summary>See the manifest</summary>
      <pre>{{.ManifestJSON}}</pre>
    </details>
    <p class="hint">Next you'll install the app, which takes one click in Slack.</p>
  </section>
  {{else if not .Status.Installed}}
  <section class="card">
    <h2>Install it in your workspace</h2>
    <ol>
      <li>Click <b>Install to Slack</b>. Slack lists what the app may do: post messages and add the <code>{{.Command}}</code> command.</li>
      <li>Check the workspace in the top right of Slack's page and click <b>Allow</b>.</li>
      <li>Slack sends you back here when it's done.</li>
    </ol>
    <p><a class="button" href="{{.InstallURL}}">Install to Slack</a></p>
    <p class="hint">If your workspace needs an admin to approve new apps, Slack offers to request approval instead. Once an admin approves, come back to this page and click <b>Install to Slack</b> again.</p>
  </section>
  {{else}}
  <section class="card">
    <h2>Installed{{if .Status.TeamName}} in {{.Status.TeamName}}{{end}}</h2>
    <ol>
      {{if .Channels}}<li>The app posts in {{range $i, $c := .Channels}}{{if $i}}, {{end}}{{if $c.URL}}<a href="{{$c.URL}}" target="_blank" rel="noopener">{{$c.ID}}</a>{{else}}{{$c.ID}}{{end}}{{end}}. Invite it to the private ones: type <code>/invite @{{.AppName}}</code> there. Public channels need no invite.</li>
      {{else}}<li>Set <code>APP_SLACK_CHANNEL</code> to the ID of the channel the app posts in, and invite the app to it if it's private: type <code>/invite @{{.AppName}}</code> there.</li>{{end}}
      <li>Let people run <code>{{.Command}} sync</code> by adding their Slack user IDs to <code>APP_SLACK_COMMAND_ALLOWED_USERS</code>.{{if .Installer}} Yours is <code>{{.Installer}}</code>.{{end}} Anyone can run <code>{{.Command}} help</code>.</li>
      <li>Turn this page off (<code>APP_SLACK_SETUP_ENABLED=false</code>) and redeploy.</li>
    </ol>
    <p class="muted">Changed the app's scopes or command? <a href="{{.InstallURL}}">Reinstall</a>. It stays in this workspace.</p>
  </section>
  {{end}}
</main>
</body>
</html>
`))
