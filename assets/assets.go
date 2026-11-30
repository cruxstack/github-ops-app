// Package assets holds files built into the binary.
package assets

import _ "embed"

// Icon is the icon of both the Slack app and the GitHub App: a 1024x1024
// PNG, under the 1 MB GitHub takes, rendered from icon.svg.
//
//go:embed icon.png
var Icon []byte
