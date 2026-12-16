// Package assets embeds the stylesheets and scripts the app serves under
// /assets/{version}/ (architecture 3.5). The files are copies of
// ../resources/css and ../resources/js, written by `go run ./tools/syncassets`;
// edit the PHP tree, never these copies.
package assets

import "embed"

// FS holds css/ and js/. "all:" keeps a file whose name starts with "_",
// which PHP serves; the asset manifest skips dotfiles itself.
//
//go:embed all:css all:js
var FS embed.FS
