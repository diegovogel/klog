package static

import "strings"

// PWAContentType is the Content-Type routes/web.php sends with the manifest.
const PWAContentType = "application/manifest+json"

// PWAManifest is the body routes/web.php's manifest.webmanifest closure
// sends: response()->json with Laravel's default encoding options (0), so
// json_encode escapes "/" and writes every non-ASCII character as \uXXXX.
func PWAManifest(appName string) []byte {
	name := string(AppendJSONString(nil, appName, true))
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
