// Package desktop embeds the offline assets served to Tableau by the local CLI.
package desktop

import "embed"

// Assets contains the public pane. No installation identity or credentials belong here.
//
//go:embed *.js *.html *.css
var Assets embed.FS
