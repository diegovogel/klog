package store

import "database/sql"

// Row structs mirror the domain tables column for column. Timestamps are the
// stored TEXT (FormatTime); nullable columns are sql.Null.

// Text is a nullable TEXT column.
type Text = sql.Null[string]

// Truthy is a nullable text column in a PHP condition: not NULL, not ""
// and not "0".
func Truthy(t Text) bool { return t.Valid && t.V != "" && t.V != "0" }

// Int is a nullable INTEGER column.
type Int = sql.Null[int64]

// User is a users row.
type User struct {
	ID                     int64
	Name                   string
	Email                  string
	EmailVerifiedAt        Text
	Password               string
	RememberToken          Text
	CreatedAt              Text
	UpdatedAt              Text
	TwoFactorMethod        Text
	TwoFactorSecret        Text // sealed k1:, AAD users.two_factor_secret:<id>
	TwoFactorRecoveryCodes Text // sealed k1:, AAD users.two_factor_recovery_codes:<id>
	TwoFactorConfirmedAt   Text
	Role                   UserRole
	DeactivatedAt          Text
	SessionInvalidatedAt   Text
	SessionEpoch           int64 // D40: a session older than this is stale
}

// UserInvite is a user_invites row.
type UserInvite struct {
	ID         int64
	UserID     int64
	Token      string
	ExpiresAt  string
	AcceptedAt Text
	CreatedAt  Text
	UpdatedAt  Text
}

// Memory is a memories row.
type Memory struct {
	ID         int64
	Title      Text
	Content    Text
	CreatedAt  Text
	UpdatedAt  Text
	DeletedAt  Text
	MemoryDate Text
	UserID     int64
}

// Media is a media row.
type Media struct {
	ID               int64
	MediableType     MediableType
	MediableID       int64
	Filename         string
	OriginalFilename string
	MimeType         string
	Size             int64
	Path             string
	Type             MediaType
	Metadata         Text
	Order            int64
	CreatedAt        Text
	UpdatedAt        Text
	DeletedAt        Text
	CapturedAt       Text
	ProcessingStatus ProcessingStatus
}

// WebClipping is a web_clippings row.
type WebClipping struct {
	ID                 int64
	MemoryID           int64
	URL                string
	CreatedAt          Text
	UpdatedAt          Text
	DeletedAt          Text
	Title              Text
	Content            Text
	FetchAttempts      int64
	ScreenshotAttempts int64
}

// Tag is a tags row.
type Tag struct {
	ID        int64
	Name      string
	Slug      string
	CreatedAt Text
	UpdatedAt Text
	DeletedAt Text
}

// Child is a children row.
type Child struct {
	ID        int64
	Name      string
	CreatedAt Text
	UpdatedAt Text
	DeletedAt Text
}

// Pivot is a memory_tag or child_memory row: OtherID is the tag or child.
type Pivot struct {
	ID        int64
	MemoryID  int64
	OtherID   int64
	CreatedAt Text
	UpdatedAt Text
}

// UploadSession is an upload_sessions row.
type UploadSession struct {
	ID                   string
	UserID               int64
	OriginalFilename     string
	MimeType             string
	TotalSize            int64
	TotalChunks          int64
	ReceivedChunks       int64
	ReceivedChunkIndices string // JSON list, as Laravel's json cast writes it
	Path                 Text
	CompletedAt          Text
	CreatedAt            Text
	UpdatedAt            Text
}

// AppSetting is an app_settings row.
type AppSetting struct {
	ID        int64
	Key       string
	Value     Text
	CreatedAt Text
	UpdatedAt Text
}

// SearchRow is one memories_fts row; its rowid is the memory id.
type SearchRow struct {
	MemoryID     int64
	Title        Text
	Content      Text
	TagNames     Text
	ClippingURLs Text
}

// NewText is a non-NULL Text.
func NewText(s string) Text { return Text{V: s, Valid: true} }

// Device is a two_factor_remembered_devices row.
type Device struct {
	ID         int64
	UserID     int64
	TokenHash  string // SHA-256 hex of the cookie value
	ExpiresAt  string
	LastUsedAt Text
	CreatedAt  Text
	UpdatedAt  Text
}

// NewUserRow is what User::create writes: the given columns plus both
// timestamps. An empty Role leaves the column's default, 'member'.
type NewUserRow struct {
	Name     string
	Email    string
	Password string // a bcrypt hash
	Role     UserRole
}

// RevokeRow is what a revocation writes beside the epoch, the time and
// updated_at. A NULL field leaves its column unchanged.
type RevokeRow struct {
	Password      Text // a new bcrypt hash
	RememberToken Text // a new 60-character token
	DeactivatedAt Text // a stored timestamp
}
