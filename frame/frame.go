// Package frame only carries frame.js, the widget that shows an untrusted
// page from its own origin in a window inside the application.
package frame

import "embed"

// Widgets holds frame.js, for the application to serve beside client.js.
//
//go:embed frame.js
var Widgets embed.FS
