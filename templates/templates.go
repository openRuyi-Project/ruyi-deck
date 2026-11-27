// Package templates embeds HTML templates compiled into the ruyi-deck binary.
package templates

import _ "embed"

// IndexHTML is the embedded HTML template for Dailybuild per-target index.html pages.
//
//go:embed index.html.tmpl
var IndexHTML string
