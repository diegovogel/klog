// Package public embeds the files nginx served from ../public before the
// port: the service worker, robots.txt, the favicons and the PWA icons
// (architecture 2.1). They are copies written by `go run ./tools/syncassets`;
// edit the PHP tree, never these copies.
package public

import "embed"

//go:embed sw.js robots.txt favicon.ico favicon.svg favicon-96x96.png apple-touch-icon.png all:icons
var FS embed.FS
