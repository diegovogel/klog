package store

import "fmt"

// Enums are string types with Parse functions. An unknown stored value is an
// error, never a default (architecture 4.2). Values are PHP's (app/Enums).

// UserRole is App\Enums\UserRole.
type UserRole string

const (
	RoleAdmin  UserRole = "admin"
	RoleMember UserRole = "member"
)

// ParseUserRole reads a stored users.role.
func ParseUserRole(s string) (UserRole, error) {
	switch r := UserRole(s); r {
	case RoleAdmin, RoleMember:
		return r, nil
	}
	return "", fmt.Errorf("store: unknown user role %q", s)
}

// TwoFactorMethod is App\Enums\TwoFactorMethod.
type TwoFactorMethod string

const (
	TwoFactorEmail         TwoFactorMethod = "email"
	TwoFactorAuthenticator TwoFactorMethod = "authenticator"
)

// ParseTwoFactorMethod reads a stored users.two_factor_method.
func ParseTwoFactorMethod(s string) (TwoFactorMethod, error) {
	switch m := TwoFactorMethod(s); m {
	case TwoFactorEmail, TwoFactorAuthenticator:
		return m, nil
	}
	return "", fmt.Errorf("store: unknown two-factor method %q", s)
}

// MediaType is App\Enums\MediaType.
type MediaType string

const (
	MediaImage MediaType = "image"
	MediaVideo MediaType = "video"
	MediaAudio MediaType = "audio"
)

// ParseMediaType reads a stored media.type.
func ParseMediaType(s string) (MediaType, error) {
	switch m := MediaType(s); m {
	case MediaImage, MediaVideo, MediaAudio:
		return m, nil
	}
	return "", fmt.Errorf("store: unknown media type %q", s)
}

// ProcessingStatus is App\Enums\ProcessingStatus.
type ProcessingStatus string

const (
	ProcessingPending    ProcessingStatus = "pending"
	ProcessingProcessing ProcessingStatus = "processing"
	ProcessingComplete   ProcessingStatus = "complete"
	ProcessingFailed     ProcessingStatus = "failed"
)

// ParseProcessingStatus reads a stored media.processing_status.
func ParseProcessingStatus(s string) (ProcessingStatus, error) {
	switch p := ProcessingStatus(s); p {
	case ProcessingPending, ProcessingProcessing, ProcessingComplete, ProcessingFailed:
		return p, nil
	}
	return "", fmt.Errorf("store: unknown processing status %q", s)
}

// MediableType is media.mediable_type. Laravel stores the PHP class name;
// the Go schema stores these plain values (plan, "Data import").
type MediableType string

const (
	MediableMemory      MediableType = "memory"
	MediableWebClipping MediableType = "web_clipping"
)

// ParseMediableType reads a stored media.mediable_type.
func ParseMediableType(s string) (MediableType, error) {
	switch m := MediableType(s); m {
	case MediableMemory, MediableWebClipping:
		return m, nil
	}
	return "", fmt.Errorf("store: unknown mediable type %q", s)
}
