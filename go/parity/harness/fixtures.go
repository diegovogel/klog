package harness

import "time"

// Fixtures writes test data straight into a running instance's database, in
// the schema of its target, and reads rows back for assertions. Time-based
// cases are set up by writing timestamps, never by moving a clock.
//
// The PHP writer (phpWriter) writes Laravel's schema, the Go writer
// (goWriter) the Go app's. The domain tables have the same shape on both;
// what differs is how the two-factor columns are sealed.
type Fixtures interface {
	CreateUser(u User) (int64, error)
	CreateMemory(m Memory) (int64, error)
	// CreateMedia writes a media row (not its file) and returns its id.
	CreateMedia(m Media) (int64, error)
	// Exec runs SQL and returns what it printed, one row per line.
	Exec(sql string) (string, error)
	// Rows runs a query and returns its rows as column maps.
	Rows(query string) ([]map[string]any, error)
}

// User is a user fixture. Zero values give an active member without 2FA.
type User struct {
	Name          string   // default "Test User"
	Email         string   // required
	Password      string   // plain text, stored as a $2y$ bcrypt hash; default "password"
	Role          string   // "admin" or "member" (default)
	TwoFactor     string   // "" or "email"
	RecoveryCodes []string // plain codes, stored hashed and sealed as the target app does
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

// Media is a media row on a memory, or on a web clipping as its screenshot,
// and its file. The writer stores the row as each app stores it
// (mediable_type "App\Models\Memory" or "App\Models\WebClipping" on PHP,
// "memory" or "web_clipping" on Go; the other columns are the same), and
// Instance.CreateMedia writes the file where the target keeps media.
type Media struct {
	MemoryID         int64  // required, unless ClippingID is set
	ClippingID       int64  // set instead of MemoryID for a clipping's screenshot
	Filename         string // required
	OriginalFilename string // may hold any byte, NUL included
	MimeType         string // required
	Type             string // image, video or audio; required
	Path             string // relative to the media folder; required
	Size             int64  // default len(File)
	Status           string // processing_status; default "complete"
	Order            int
	Metadata         string // JSON, or "" for NULL
	Trashed          bool

	// File is written at Path when HasFile is set (an empty file too);
	// ModTime, when set, becomes its modification time.
	File    []byte
	HasFile bool
	ModTime time.Time
}
