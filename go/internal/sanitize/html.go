// Package sanitize holds byte-for-byte ports of the PHP code that writes and
// reads stored HTML: HtmlSanitizer (memory content), the web clipping
// extractor, SearchIndexer::extractText, and the PHP string functions they
// are built on (strip_tags, html_entity_decode, htmlspecialchars, trim,
// strtolower, mb_strtolower). None of it parses HTML: the PHP code is
// strip_tags plus PCRE, and the port copies that exactly, held to goldens
// written by PHP (testdata/golden, architecture 13.5).
//
// HTML is the only way trusted markup reaches a template (architecture 3.3).
package sanitize

import "html/template"

// HTML is markup the app trusts: the output of Memory or Extract, stored
// content that passed StoredMemory or StoredClipping, Escape's output, or a
// Link built from escaped parts.
// The zero value is the empty string.
type HTML struct{ s string }

// String is the markup itself, as the store writes it.
func (h HTML) String() string { return h.s }

// Template is the only conversion to template.HTML in the code base.
func (h HTML) Template() template.HTML { return template.HTML(h.s) }
