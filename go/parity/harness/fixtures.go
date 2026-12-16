package harness

import (
	"errors"
	"time"
)

// Fixtures writes test data straight into a running instance's database, in
// the schema of its target, and reads rows back for assertions. Time-based
// cases are set up by writing timestamps, never by moving a clock.
//
// The PHP writer (phpWriter) writes Laravel's schema. The Go writer arrives
// with the Go schema in phase 3; until then it returns ErrGoFixtures, which
// fails any Go-target test that needs fixtures.
type Fixtures interface {
	CreateUser(u User) (int64, error)
	CreateMemory(m Memory) (int64, error)
	// Exec runs SQL and returns what it printed, one row per line.
	Exec(sql string) (string, error)
	// Rows runs a query and returns its rows as column maps.
	Rows(query string) ([]map[string]any, error)
}

// ErrGoFixtures is what every Go-target fixture call returns in phase 2.
var ErrGoFixtures = errors.New("fixtures on the Go target: not implemented until phase 4")

// User is a user fixture. Zero values give an active member without 2FA.
type User struct {
	Name          string   // default "Test User"
	Email         string   // required
	Password      string   // plain text, stored as a $2y$ bcrypt hash; default "password"
	Role          string   // "admin" or "member" (default)
	TwoFactor     string   // "" or "email"
	RecoveryCodes []string // plain codes, stored hashed and encrypted as Laravel does
	Deactivated   bool
}

// Memory is a memory fixture. The writer stores exactly what the app would
// store after the create form, and refuses values the form would have
// changed, so a fixture can never hold data the app cannot write.
type Memory struct {
	UserID  int64
	Title   string    // "" is stored as NULL, as ConvertEmptyStringsToNull does
	Content string    // HTML that the sanitizer leaves unchanged; "" is NULL
	Date    time.Time // memory_date (the day only); default yesterday, UTC
	Tags    []Tag     // attached in this order; an existing slug is reused
}

// Tag is a tag by name and explicit slug. The writer checks the slug against
// the app's own rule instead of computing it, so a wrong expectation in a
// test shows up as a refusal.
type Tag struct {
	Name string
	Slug string
}

// goWriter is the Go-schema writer. Phase 4, the first phase whose parity
// tests need Go fixtures, implements it.
type goWriter struct{}

func (goWriter) CreateUser(User) (int64, error)        { return 0, ErrGoFixtures }
func (goWriter) CreateMemory(Memory) (int64, error)    { return 0, ErrGoFixtures }
func (goWriter) Exec(string) (string, error)           { return "", ErrGoFixtures }
func (goWriter) Rows(string) ([]map[string]any, error) { return nil, ErrGoFixtures }
