// Package static serves what PHP served as files: the versioned CSS and JS
// (App\Services\AssetManifest, AssetController), the file response both they
// and media use (Symfony's BinaryFileResponse, architecture 9.4) and the PWA
// manifest (routes/web.php). Architecture 3.5.
package static

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
)

// assetRoots are the folders AppServiceProvider gives AssetManifest, each
// served under its own name.
var assetRoots = []string{"css", "js"}

// vcsFolders are skipped as Laravel's File::allFiles skips them: Symfony
// Finder ignores these version-control folders by default (Finder.php,
// $vcsPatterns), dotted or not.
var vcsFolders = []string{".svn", "_svn", "CVS", "_darcs", ".arch-params", ".monotone", ".bzr", ".git", ".hg"}

// Manifest is the scanned list of asset files and their version.
type Manifest struct {
	files   []string // sorted in byte order
	version string
}

// NewManifest scans the css and js folders of fsys, as AssetManifest::files
// does: .css and .js files at any depth, links, dotfiles and dot folders
// skipped, sorted in byte order of the slash path (a directory walk would
// put js/lib/ before js/lib.js). A missing folder is skipped, as PHP's
// is_dir check does. The version is computed here, from the contents.
func NewManifest(fsys fs.FS) (*Manifest, error) {
	var files []string
	for _, root := range assetRoots {
		info, err := fs.Stat(fsys, root)
		if errors.Is(err, fs.ErrNotExist) || (err == nil && !info.IsDir()) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("static: %s: %w", root, err)
		}
		err = fs.WalkDir(fsys, root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if p == root {
				return nil
			}
			name := d.Name()
			if d.IsDir() {
				if strings.HasPrefix(name, ".") || slices.Contains(vcsFolders, name) {
					return fs.SkipDir
				}
				return nil
			}
			// A link could point outside the folders; a link to a folder is
			// not followed either (Finder without followLinks).
			if strings.HasPrefix(name, ".") || !d.Type().IsRegular() {
				return nil
			}
			if ext := path.Ext(name); ext == ".css" || ext == ".js" {
				files = append(files, p)
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("static: scanning %s: %w", root, err)
		}
	}
	slices.Sort(files)

	h := sha256.New()
	for _, f := range files {
		b, err := fs.ReadFile(fsys, f)
		if err != nil {
			return nil, fmt.Errorf("static: %w", err)
		}
		h.Write([]byte(f))
		h.Write([]byte{0})
		h.Write(b)
		h.Write([]byte{0})
	}
	return &Manifest{files: files, version: hex.EncodeToString(h.Sum(nil))[:16]}, nil
}

// Version is the first 16 hex characters of SHA-256 over, for each file in
// order, its path, NUL, its contents and NUL (AssetManifest::version).
func (m *Manifest) Version() string { return m.version }

// URL is the address of an asset, "/assets/<version>/<path>", encoded as
// Laravel's route() encodes it (RouteUrlGenerator::to: rawurlencode, then
// its $dontEncode characters put back).
func (m *Manifest) URL(p string) string {
	return routeEncode("/assets/" + m.version + "/" + p)
}

// Lookup returns the file's path in the scanned FS for a relative asset
// path. It is an exact lookup in the scanned list, never a path built from
// the argument (AssetManifest::path).
func (m *Manifest) Lookup(p string) (string, bool) {
	if _, ok := slices.BinarySearch(m.files, p); !ok {
		return "", false
	}
	return p, true
}

// Files lists the asset paths in byte order.
func (m *Manifest) Files() []string { return slices.Clone(m.files) }

// dontEncode is RouteUrlGenerator::$dontEncode: the bytes rawurlencode
// escapes that Laravel puts back.
const dontEncode = "/@:;,=+!*|?&#%"

func routeEncode(s string) string {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case 'A' <= c && c <= 'Z', 'a' <= c && c <= 'z', '0' <= c && c <= '9',
			c == '-', c == '_', c == '.', c == '~', strings.IndexByte(dontEncode, c) >= 0:
			b.WriteByte(c)
		default:
			b.WriteByte('%')
			b.WriteByte(hexDigits[c>>4])
			b.WriteByte(hexDigits[c&15])
		}
	}
	return b.String()
}
