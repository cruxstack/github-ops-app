// Package assets holds files built into the binary.
package assets

import _ "embed"

// SlackIcon is the Slack app's icon, a 1024x1024 PNG.
//
//go:embed slack/icon.png
var SlackIcon []byte
