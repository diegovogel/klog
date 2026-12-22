package cli

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/diegovogel/klog/internal/sanitize"
)

// consoleFormatter is Symfony's OutputFormatter as artisan runs it on a
// command's output without colours (symfony/console 7.4,
// Formatter/OutputFormatter.php, format with no wrapping): every message
// written with $this->line, $this->info or a question goes through it, so a
// memory's title or a --before value is markup there. Style tags
// (<info>, </>, <fg=red;options=bold>...) are removed, "\<" and "\>"
// print "<" and ">", any other tag prints as it is, and a NUL byte prints
// as a backslash. A close tag that matches no open style, an unknown
// colour and an unknown option are exceptions, which end the command.
//
// The style stack lives as long as the output: a style a title leaves open
// is still open for the next line, as in PHP.
type consoleFormatter struct {
	env   []string
	stack []consoleStyle
	// warned is set by the first $this->warn, which registers a "warning"
	// style for the rest of the command.
	warned bool
}

// consoleStyle is one style. Its key is what Symfony compares when a close
// tag pops the stack, OutputFormatterStyle::apply of an empty text: the
// colour and option codes, and a hyperlink's URL when the terminal shows
// hyperlinks.
type consoleStyle struct {
	fg, bg  string
	options []string
	href    *string
}

func (s consoleStyle) key(hrefs bool) string {
	var set, unset []string
	if s.fg != "" {
		set, unset = append(set, s.fg), append(unset, "39")
	}
	if s.bg != "" {
		set, unset = append(set, s.bg), append(unset, "49")
	}
	for _, o := range s.options {
		set, unset = append(set, strconv.Itoa(consoleOptions[o][0])), append(unset, strconv.Itoa(consoleOptions[o][1]))
	}
	text := ""
	if hrefs && s.href != nil {
		text = "\x1b]8;;" + *s.href + "\x1b\\\x1b]8;;\x1b\\"
	}
	return consoleSGR(set) + text + consoleSGR(unset)
}

func consoleSGR(codes []string) string {
	if len(codes) == 0 {
		return ""
	}
	return "\x1b[" + strings.Join(codes, ";") + "m"
}

// consoleNamedStyles are OutputFormatter's own styles; Laravel adds none.
var consoleNamedStyles = map[string]consoleStyle{
	"error":    {fg: "37", bg: "41"},
	"info":     {fg: "32"},
	"comment":  {fg: "33"},
	"question": {fg: "30", bg: "46"},
}

// Color.php's lists, in its order (the order its messages name them).
var (
	consoleColorNames  = []string{"black", "red", "green", "yellow", "blue", "magenta", "cyan", "white", "default"}
	consoleBrightNames = []string{"gray", "bright-red", "bright-green", "bright-yellow", "bright-blue", "bright-magenta", "bright-cyan", "bright-white"}
	consoleOptionNames = []string{"bold", "underscore", "blink", "reverse", "conceal"}
	consoleOptions     = map[string][2]int{"bold": {1, 22}, "underscore": {4, 24}, "blink": {5, 25}, "reverse": {7, 27}, "conceal": {8, 28}}
)

// format is OutputFormatter::format($message).
func (f *consoleFormatter) format(msg string) (string, error) {
	var out strings.Builder
	offset := 0
	for _, t := range consoleTags(msg) {
		out.WriteString(consoleUnescape(msg[offset:t.start]))
		offset = t.end
		if !t.open && t.name == "" {
			if len(f.stack) > 0 {
				f.stack = f.stack[:len(f.stack)-1]
			}
			continue
		}
		style, ok, err := f.styleFromString(t.name)
		if err != nil {
			return "", err
		}
		switch {
		case !ok:
			out.WriteString(consoleUnescape(msg[t.start:t.end]))
		case t.open:
			f.stack = append(f.stack, style)
		default:
			if err := f.pop(style); err != nil {
				return "", err
			}
		}
	}
	out.WriteString(consoleUnescape(msg[offset:]))
	return strings.ReplaceAll(out.String(), "\x00", `\`), nil
}

// pop is OutputFormatterStyleStack::pop($style): an empty stack pops
// nothing; otherwise the stack is cut below the topmost style that
// applies the same codes.
func (f *consoleFormatter) pop(style consoleStyle) error {
	if len(f.stack) == 0 {
		return nil
	}
	hrefs := f.hyperlinks()
	want := style.key(hrefs)
	for i := len(f.stack) - 1; i >= 0; i-- {
		if f.stack[i].key(hrefs) == want {
			f.stack = f.stack[:i]
			return nil
		}
	}
	return printed("Incorrectly nested style tag found.")
}

// consoleLiteral makes text that may quote a remote server print as it is:
// no style tag in it can end the command, and no control character reaches
// the terminal.
func consoleLiteral(s string) string {
	var b strings.Builder
	var last rune
	for _, r := range s {
		switch {
		case r < 0x20 || (r >= 0x7F && r < 0xA0):
			r = ' '
		case (r == '<' || r == '>') && last != '\\':
			b.WriteByte('\\')
		}
		b.WriteRune(r)
		last = r
	}
	// A trailing backslash would escape the tag that follows; format turns
	// a NUL back into one.
	out := b.String()
	kept := strings.TrimRight(out, `\`)
	return kept + strings.Repeat("\x00", len(out)-len(kept))
}

// consoleUnescape is applyCurrentStyle's str_replace(['\<', '\>'], ['<', '>']).
func consoleUnescape(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, `\<`, "<"), `\>`, ">")
}

type consoleTag struct {
	start, end int
	open       bool
	name       string
}

// consoleTags is format's preg_match_all over the message, bytes as PCRE
// reads them without the u flag:
//
//	#(?<!\\)<(([a-z](?:[^\\<>]++|\\.)*+)|/([a-z][^<>]*+)?)>#ix
func consoleTags(s string) []consoleTag {
	letter := func(c byte) bool { return c|0x20 >= 'a' && c|0x20 <= 'z' }
	var tags []consoleTag
	for p := 0; p < len(s); p++ {
		if s[p] != '<' || (p > 0 && s[p-1] == '\\') || p+1 >= len(s) {
			continue
		}
		i := p + 1
		open := s[i] != '/'
		if open {
			if !letter(s[i]) {
				continue
			}
			i++
			for i < len(s) {
				if c := s[i]; c != '\\' && c != '<' && c != '>' {
					i++
				} else if c == '\\' && i+1 < len(s) && s[i+1] != '\n' {
					i += 2
				} else {
					break
				}
			}
		} else {
			i++
			if i < len(s) && letter(s[i]) {
				j := i + 1
				for j < len(s) && s[j] != '<' && s[j] != '>' {
					j++
				}
				if j < len(s) && s[j] == '>' {
					i = j
				}
			}
		}
		if i >= len(s) || s[i] != '>' {
			continue
		}
		name := s[p+1 : i]
		if !open {
			name = name[1:]
		}
		tags = append(tags, consoleTag{start: p, end: i + 1, open: open, name: name})
		p = i
	}
	return tags
}

// styleFromString is createStyleFromString: a named style (any case), or
// "key=value" pairs separated by ";" where every key is fg, bg, href or
// options; anything else is no style (ok false), so the tag prints as text.
func (f *consoleFormatter) styleFromString(s string) (consoleStyle, bool, error) {
	name := sanitize.LowerASCII(s)
	if name == "warning" && f.warned {
		name = "comment" // the same yellow
	}
	if st, ok := consoleNamedStyles[name]; ok {
		return st, true, nil
	}
	pairs := consolePairs(s)
	if len(pairs) == 0 {
		return consoleStyle{}, false, nil
	}
	var st consoleStyle
	for _, kv := range pairs {
		switch sanitize.LowerASCII(kv[0]) {
		case "fg", "bg":
			code, err := f.color(sanitize.LowerASCII(kv[1]), sanitize.LowerASCII(kv[0]) == "bg")
			if err != nil {
				return consoleStyle{}, false, err
			}
			if sanitize.LowerASCII(kv[0]) == "bg" {
				st.bg = code
			} else {
				st.fg = code
			}
		case "href":
			url := consoleUnescapeHref(kv[1])
			st.href = &url
		case "options":
			for _, o := range strings.FieldsFunc(sanitize.LowerASCII(kv[1]), func(r rune) bool { return r == ',' || r == ';' }) {
				if _, ok := consoleOptions[o]; !ok {
					return consoleStyle{}, false, printed(fmt.Sprintf("Invalid option specified: \"%s\". Expected one of (%s).", o, strings.Join(consoleOptionNames, ", ")))
				}
				if !slices.Contains(st.options, o) {
					st.options = append(st.options, o)
				}
			}
		default:
			return consoleStyle{}, false, nil
		}
	}
	return st, true, nil
}

// consoleUnescapeHref is preg_replace('{\\([<>])}', '$1', $url).
func consoleUnescapeHref(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) && (s[i+1] == '<' || s[i+1] == '>') {
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// consolePairs is preg_match_all('/([^=]+)=([^;]+)(;|$)/', $s,
// PREG_SET_ORDER): a key runs to the next "=", a value to the next ";" or
// the end. A start that cannot match moves the search one byte on.
func consolePairs(s string) [][2]string {
	var pairs [][2]string
	for i := 0; i < len(s); {
		eq := strings.IndexByte(s[i:], '=')
		if eq <= 0 {
			if eq < 0 {
				break
			}
			i++
			continue
		}
		eq += i
		end := eq + 1
		for end < len(s) && s[end] != ';' {
			end++
		}
		if end == eq+1 {
			i++
			continue
		}
		pairs = append(pairs, [2]string{s[i:eq], s[eq+1 : end]})
		i = end
		if i < len(s) {
			i++
		}
	}
	return pairs
}

// color is Color::parseColor for a value already lowercased: a name, a
// bright name, or #rgb / #rrggbb in the terminal's colour mode.
func (f *consoleFormatter) color(name string, background bool) (string, error) {
	prefix, bright := "3", "9"
	if background {
		prefix, bright = "4", "10"
	}
	if strings.HasPrefix(name, "#") {
		code, err := f.hexColor(name)
		if err != nil {
			return "", err
		}
		return prefix + code, nil
	}
	for i, n := range consoleColorNames {
		if n == name {
			if n == "default" {
				i = 9
			}
			return prefix + strconv.Itoa(i), nil
		}
	}
	for i, n := range consoleBrightNames {
		if n == name {
			return bright + strconv.Itoa(i), nil
		}
	}
	return "", printed(fmt.Sprintf("Invalid \"%s\" color; expected one of (%s).", name,
		strings.Join(append(append([]string{}, consoleColorNames...), consoleBrightNames...), ", ")))
}

// hexColor is AnsiColorMode::convertFromHexToAnsiColorCode in the mode
// Terminal::getColorMode reads from COLORTERM and TERM (Ansi4 by
// default). hexdec skips what is not a hex digit.
func (f *consoleFormatter) hexColor(name string) (string, error) {
	hex := strings.ReplaceAll(name, "#", "")
	if len(hex) == 3 {
		hex = string([]byte{hex[0], hex[0], hex[1], hex[1], hex[2], hex[2]})
	}
	if len(hex) != 6 {
		return "", printed(fmt.Sprintf("Invalid \"#%s\" color.", hex))
	}
	var v int64
	for i := 0; i < len(hex); i++ {
		if d, err := strconv.ParseInt(hex[i:i+1], 16, 64); err == nil {
			v = v*16 + d
		}
	}
	r, g, b := float64(v>>16&255), float64(v>>8&255), float64(v&255)
	switch f.colorMode() {
	case 24:
		return fmt.Sprintf("8;2;%d;%d;%d", int(r), int(g), int(b)), nil
	case 8:
		var c int
		switch {
		case r == g && g == b && r < 8:
			c = 16
		case r == g && g == b && r > 248:
			c = 231
		case r == g && g == b:
			c = int(math.Round((r-8)/247*24)) + 232
		default:
			c = 16 + 36*int(math.Round(r/255*5)) + 6*int(math.Round(g/255*5)) + int(math.Round(b/255*5))
		}
		return "8;5;" + strconv.Itoa(c), nil
	}
	c := int(math.Round(b/255))<<2 | int(math.Round(g/255))<<1 | int(math.Round(r/255))
	return strconv.Itoa(c), nil
}

// colorMode is Terminal::getColorMode: 24 (truecolor), 8 (256color) or 4.
func (f *consoleFormatter) colorMode() int {
	for _, name := range []string{"COLORTERM", "TERM"} {
		v, ok := f.getenv(name)
		if !ok {
			continue
		}
		v = sanitize.LowerASCII(v)
		if strings.Contains(v, "truecolor") {
			return 24
		}
		if strings.Contains(v, "256color") {
			return 8
		}
	}
	return 4
}

// hyperlinks is OutputFormatterStyle's handlesHrefGracefully: whether a
// style's URL is part of what pop compares.
func (f *consoleFormatter) hyperlinks() bool {
	if v, _ := f.getenv("TERMINAL_EMULATOR"); v == "JetBrains-JediTerm" {
		return false
	}
	if v, _ := f.getenv("KONSOLE_VERSION"); v != "" && v != "0" && phpIntval(v) <= 201100 {
		return false
	}
	_, idea := f.getenv("IDEA_INITIAL_DIRECTORY")
	return !idea
}

func (f *consoleFormatter) getenv(name string) (string, bool) {
	for i := len(f.env) - 1; i >= 0; i-- {
		if k, v, ok := strings.Cut(f.env[i], "="); ok && k == name {
			return v, true
		}
	}
	return "", false
}

// phpIntval is (int) of a string: optional leading whitespace and sign,
// then the leading digits.
func phpIntval(s string) int64 {
	s = strings.TrimLeft(s, " \t\n\r\v\f")
	neg := false
	if s != "" && (s[0] == '+' || s[0] == '-') {
		neg = s[0] == '-'
		s = s[1:]
	}
	var n int64
	for i := 0; i < len(s) && s[i] >= '0' && s[i] <= '9'; i++ {
		if n > (math.MaxInt64-9)/10 {
			break
		}
		n = n*10 + int64(s[i]-'0')
	}
	if neg {
		return -n
	}
	return n
}
