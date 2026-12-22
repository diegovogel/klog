package testkit

import (
	"bufio"
	"encoding/json"
	"html"
	"strings"
	"sync"
	"testing"
)

// minSensitive is the shortest value the log scan looks for: a shorter one
// ("0", a two-letter name) would match ordinary text by chance.
const minSensitive = 6

// sensitive is the set of values a test used that no log record may hold
// (architecture 10): KLOG_SECRET, the passwords, tokens and codes testkit
// wrote or the test registered.
type sensitive struct {
	mu     sync.Mutex
	values map[string]bool
}

func (s *sensitive) add(values ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.values == nil {
		s.values = map[string]bool{}
	}
	for _, v := range values {
		if len(v) >= minSensitive {
			s.values[v] = true
		}
	}
}

func (s *sensitive) list() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.values))
	for v := range s.values {
		out = append(out, v)
	}
	return out
}

// Sensitive adds values (a password, an email code, a token) to the ones
// the end-of-test log scan looks for. Values shorter than six bytes are
// ignored.
func (a *App) Sensitive(values ...string) { a.scan.add(values...) }

// scanLogs fails t when a captured log record holds a sensitive value in
// any string it carries (attribute names are not values), or a recorded
// error mail does, escaped or not. A record marked
// mail_transport=log is skipped while KLOG_MAIL_TRANSPORT is log: it is the
// log mail transport's whole message, which holds the code on purpose.
func (a *App) scanLogs(t testing.TB) {
	t.Helper()
	needles := a.scan.list()
	if len(needles) == 0 {
		return
	}
	for _, m := range a.errorMails() {
		for _, n := range needles {
			if strings.Contains(m.Subject, n) || strings.Contains(html.UnescapeString(m.HTML), n) {
				t.Errorf("testkit: an error mail holds a value the test marked sensitive (%.4s...): %.200s", n, m.Subject)
			}
		}
	}
	logMail := a.Config.Mail.Transport == "log"
	sc := bufio.NewScanner(strings.NewReader(a.log.String()))
	sc.Buffer(nil, 64<<20)
	for sc.Scan() {
		line := sc.Text()
		var rec map[string]any
		var strs []string
		if json.Unmarshal([]byte(line), &rec) != nil {
			strs = []string{line}
		} else {
			if logMail && rec["mail_transport"] == "log" {
				continue
			}
			strs = stringsIn(rec, nil)
		}
		for _, n := range needles {
			for _, s := range strs {
				if strings.Contains(s, n) {
					t.Errorf("testkit: a log record holds a value the test marked sensitive (%.4s...): %.600s", n, line)
				}
			}
		}
	}
}

// stringsIn collects every string value in a decoded JSON value.
func stringsIn(v any, out []string) []string {
	switch x := v.(type) {
	case string:
		out = append(out, x)
	case map[string]any:
		for _, e := range x {
			out = stringsIn(e, out)
		}
	case []any:
		for _, e := range x {
			out = stringsIn(e, out)
		}
	}
	return out
}
