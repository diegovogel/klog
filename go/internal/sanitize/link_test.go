package sanitize

import "testing"

// The expected bytes are PHP 8.5.13's '<a href="'.e($url).'">'.e($text).'</a>',
// which is what Blade compiles the card's anchor to.
func TestLink_MatchesBlade(t *testing.T) {
	for _, c := range []struct{ name, href, text, want string }{
		{"parentheses, ampersand and quotes", "https://en.wikipedia.org/wiki/Foo_(bar)?a=1&b='x'", "Foo (bar)",
			`<a href="https://en.wikipedia.org/wiki/Foo_(bar)?a=1&amp;b=&#039;x&#039;">Foo (bar)</a>`},
		{"non-ASCII and a space", "https://e.com/café x", "https://e.com/café x",
			`<a href="https://e.com/café x">https://e.com/café x</a>`},
		{"a javascript URL stays as it is", "javascript:alert(1)", "javascript:alert(1)",
			`<a href="javascript:alert(1)">javascript:alert(1)</a>`},
		{"another scheme", "ftp://e.com/f", "ftp", `<a href="ftp://e.com/f">ftp</a>`},
		{"a quote and markup cannot break out", `https://e.com/?q="><script>alert(1)</script>`, `a "quoted" <b>title</b> & more`,
			`<a href="https://e.com/?q=&quot;&gt;&lt;script&gt;alert(1)&lt;/script&gt;">a &quot;quoted&quot; &lt;b&gt;title&lt;/b&gt; &amp; more</a>`},
		{"entities are encoded again", "https://e.com/?a=1&amp;b=2", "&amp; &lt;",
			`<a href="https://e.com/?a=1&amp;amp;b=2">&amp;amp; &amp;lt;</a>`},
		{"invalid UTF-8", "https://e.com/\xff\xc3(", "bad \xed\xa0\x80 bytes",
			"<a href=\"https://e.com/��(\">bad � bytes</a>"},
		{"the empty title", "https://e.com/", "", `<a href="https://e.com/"></a>`},
		{"whitespace and case kept", " HTTPS://e.com/\t\n", "it's", "<a href=\" HTTPS://e.com/\t\n\">it&#039;s</a>"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := Link(c.href, c.text).String(); got != c.want {
				t.Errorf("Link(%q, %q)\n got:  %q\n want: %q", c.href, c.text, got, c.want)
			}
		})
	}
}
