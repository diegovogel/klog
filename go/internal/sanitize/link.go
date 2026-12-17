package sanitize

// Link is the anchor the memory card prints for a web clipping,
// <a href="{{$webClipping->url}}">{{ $text }}</a> in
// memory-card.blade.php, byte for byte: href and text each pass through
// Escape (Blade's e()) and nothing else, so a stored URL keeps its
// parentheses, quotes (as entities), spaces, non-ASCII bytes and scheme,
// javascript: included (D64, copied: only a hand-edited or imported row can
// hold such a URL, as the form accepts http and https only). html/template
// would percent-encode the URL and replace another scheme with #ZgotmplZ,
// a difference from PHP that the port does not allow, so the card builds
// the whole anchor here.
func Link(href, text string) HTML {
	return HTML{s: `<a href="` + Escape(href).s + `">` + Escape(text).s + `</a>`}
}
