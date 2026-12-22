// Package templates embeds the HTML templates (architecture 3.1). Each file
// mirrors a Blade view at the same relative path under resources/views, with
// .tmpl in place of .blade.php; errors/ holds Laravel's framework error views
// and Symfony's fallback page, and health-up.tmpl the framework's /up page.
//
// Loading (internal/web views.go): every file under components/, vendor/
// (the paginator's links() view) and settings/partials/ (the settings page's
// @include views) is parsed into one base set, each named by
// its path without ".tmpl"; every other file is a page, parsed into its own
// clone of the base set. Layouts declare the blocks "title" and "content",
// which a page fills with {{define}}.
// components/errors/minimal is the markup of Laravel's errors::minimal, whose
// blocks "errors.title", "errors.code" and "errors.message" each per-status
// page fills, as the Blade views fill their sections.
package templates

import (
	"embed"
	"html/template"
	"time"
)

//go:embed *.tmpl all:components all:auth all:errors all:vendor all:memories all:settings
var FS embed.FS

// Funcs is the closed list of template functions (architecture 3.2, plus
// route), with stub bodies: it lets a test parse the templates without the
// web package. internal/web supplies the real functions under exactly these
// names and signatures; a test there checks that the keys match. None of
// them returns markup.
//
//   - route: the path of a named route, with its parameters in order
//     (Laravel's route() gives an absolute URL; the parity normalizer
//     compares paths).
//   - old, oldList: the old input of a key (OldView), or the fallback.
//   - hasError, firstError, errorsFor: Blade's @error, $message and the
//     settings page's list of keys present (ErrorsView).
//   - plural: Str::plural for the English words the views use, by count.
//   - ucfirst: PHP's ucfirst.
//   - dateYMD, dateMJY: "Y-m-d" and "M j, Y".
//   - contains: in_array($s, $list, true).
func Funcs() template.FuncMap {
	return template.FuncMap{
		"route":      func(name string, params ...any) (string, error) { return "", nil },
		"old":        func(old any, key string, fallback ...string) string { return "" },
		"oldList":    func(old any, key string, fallback []string) []string { return nil },
		"hasError":   func(errors any, key string) bool { return false },
		"firstError": func(errors any, key string) string { return "" },
		"errorsFor":  func(errors any, keys ...string) []string { return nil },
		"plural":     func(word string, n int) string { return "" },
		"ucfirst":    func(s string) string { return "" },
		"dateYMD":    func(t time.Time) string { return "" },
		"dateMJY":    func(t time.Time) string { return "" },
		"contains":   func(list []string, s string) bool { return false },
	}
}
