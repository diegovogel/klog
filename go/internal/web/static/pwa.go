package static

import (
	"strings"
	"unicode/utf8"
)

// PWAContentType is the Content-Type routes/web.php sends with the manifest.
const PWAContentType = "application/manifest+json"

// PWAManifest is the body routes/web.php's manifest.webmanifest closure
// sends: response()->json with Laravel's default encoding options (0), so
// json_encode escapes "/" and writes every non-ASCII character as \uXXXX.
func PWAManifest(appName string) []byte {
	name := phpJSONString(appName)
	var b strings.Builder
	b.WriteString(`{"name":` + name + `,"short_name":` + name)
	b.WriteString(`,"description":"Your personal memory keeper","start_url":"\/","scope":"\/","display":"standalone",`)
	b.WriteString(`"background_color":"#faf9f7","theme_color":"#b45a35","orientation":"any","icons":[`)
	b.WriteString(`{"src":"\/icons\/icon-192.png","sizes":"192x192","type":"image\/png"},`)
	b.WriteString(`{"src":"\/icons\/icon-512.png","sizes":"512x512","type":"image\/png"},`)
	b.WriteString(`{"src":"\/icons\/icon-maskable-192.png","sizes":"192x192","type":"image\/png","purpose":"maskable"},`)
	b.WriteString(`{"src":"\/icons\/icon-maskable-512.png","sizes":"512x512","type":"image\/png","purpose":"maskable"}]}`)
	return []byte(b.String())
}

// phpJSONString is json_encode of a valid UTF-8 string with no flags
// (KLOG_APP_NAME is validated as UTF-8 without control characters, but
// every control character is handled as PHP does).
func phpJSONString(s string) string {
	const hexDigits = "0123456789abcdef"
	var b strings.Builder
	b.WriteByte('"')
	u4 := func(r rune) {
		b.WriteString(`\u`)
		for shift := 12; shift >= 0; shift -= 4 {
			b.WriteByte(hexDigits[(r>>shift)&15])
		}
	}
	for _, r := range s {
		switch {
		case r == '"':
			b.WriteString(`\"`)
		case r == '\\':
			b.WriteString(`\\`)
		case r == '/':
			b.WriteString(`\/`)
		case r == '\b':
			b.WriteString(`\b`)
		case r == '\f':
			b.WriteString(`\f`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20:
			u4(r)
		case r < utf8.RuneSelf:
			b.WriteRune(r)
		case r > 0xFFFF:
			r -= 0x10000
			u4(0xD800 + r>>10)
			u4(0xDC00 + r&0x3FF)
		default:
			u4(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}
