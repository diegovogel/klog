package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Route model bindings (architecture 2.1, Bind column; 2.2 step 8): one
// reader per bound model, a port of Laravel's implicit binding
// (Model::resolveRouteBinding, where(<route key>, $value)->first()). A miss
// is ok=false, which the bindings step answers with a 404.
//
// The key is bound as the URL's text, as Laravel binds the route parameter
// (a PHP string, so PDO::PARAM_STR). SQLite then compares it with the
// INTEGER id column under numeric affinity, exactly as it does for PHP, so
// a key such as "abc" matches nothing on both apps without a parse step
// here that could disagree with SQLite's. The one exception is a NUL byte:
// PHP's SQLite finds no id in such a key, but the one linked here (3.55)
// reads only what comes before the NUL.

const (
	// SoftDeletes: a trashed memory is not bound (no withTrashed on the route).
	memoryByRouteKeySQL = `SELECT id, title, content, created_at, updated_at, deleted_at, memory_date, user_id
FROM memories WHERE id = ? AND deleted_at IS NULL LIMIT 1`
	uploadSessionByRouteKeySQL = `SELECT id, user_id, original_filename, mime_type, total_size, total_chunks,
received_chunks, received_chunk_indices, path, completed_at, created_at, updated_at
FROM upload_sessions WHERE id = ? LIMIT 1`
)

// MemoryByRouteKey binds {memory}.
func MemoryByRouteKey(ctx context.Context, q Querier, key string) (Memory, bool, error) {
	var m Memory
	if hasNUL(key) {
		return m, false, nil
	}
	err := q.QueryRowContext(ctx, memoryByRouteKeySQL, key).Scan(&m.ID, &m.Title, &m.Content, &m.CreatedAt,
		&m.UpdatedAt, &m.DeletedAt, &m.MemoryDate, &m.UserID)
	if errors.Is(err, sql.ErrNoRows) {
		return Memory{}, false, nil
	}
	if err != nil {
		return Memory{}, false, fmt.Errorf("store: memory binding: %w", err)
	}
	return m, true, nil
}

// UserByRouteKey binds {user}.
func UserByRouteKey(ctx context.Context, q Querier, key string) (User, bool, error) {
	if hasNUL(key) {
		return User{}, false, nil
	}
	return scanUser(q.QueryRowContext(ctx, userByIDSQL, key), "user binding")
}

func hasNUL(key string) bool { return strings.IndexByte(key, 0) >= 0 }

// uuidRE is Str::isUuid without a version.
var uuidRE = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// UploadSessionByRouteKey binds {uploadSession}. UploadSession uses
// HasUuids, whose resolveRouteBindingQuery answers a key that is not a UUID
// with ModelNotFoundException before any query (HasUniqueStringIds).
func UploadSessionByRouteKey(ctx context.Context, q Querier, key string) (UploadSession, bool, error) {
	if !uuidRE.MatchString(key) {
		return UploadSession{}, false, nil
	}
	var u UploadSession
	err := q.QueryRowContext(ctx, uploadSessionByRouteKeySQL, key).Scan(&u.ID, &u.UserID, &u.OriginalFilename,
		&u.MimeType, &u.TotalSize, &u.TotalChunks, &u.ReceivedChunks, &u.ReceivedChunkIndices, &u.Path,
		&u.CompletedAt, &u.CreatedAt, &u.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return UploadSession{}, false, nil
	}
	if err != nil {
		return UploadSession{}, false, fmt.Errorf("store: upload session binding: %w", err)
	}
	return u, true, nil
}
