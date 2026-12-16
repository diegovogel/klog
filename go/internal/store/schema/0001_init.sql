-- Klog schema, version 1 (architecture 4.3, plan "Data import").
--
-- The domain tables are Laravel's final schema (testdata/golden/schema.json,
-- written by `php artisan migrate`): same tables, columns, column order,
-- defaults, indexes, index names and foreign keys. The differences, which
-- TestSchema_MatchesLaravel lists and checks one by one:
--   * timestamp and date columns are declared TEXT, not datetime or date, so
--     every driver returns the stored `2006-01-02 15:04:05` string unchanged;
--   * media.disk and upload_sessions.disk are dropped (always 'local');
--   * Laravel's framework tables (cache, cache_locks, jobs, job_batches,
--     failed_jobs, sessions, password_reset_tokens, migrations) are not here;
--   * the Go tables sessions, kv, jobs and schema_versions are added.
-- Until the first Go deployment this file may still change; after it, every
-- change is a new numbered file.

CREATE TABLE "users" ("id" integer primary key autoincrement not null, "name" varchar not null, "email" varchar not null, "email_verified_at" TEXT, "password" varchar not null, "remember_token" varchar, "created_at" TEXT, "updated_at" TEXT, "two_factor_method" varchar, "two_factor_secret" text, "two_factor_recovery_codes" text, "two_factor_confirmed_at" TEXT, "role" varchar not null default 'member', "deactivated_at" TEXT, "session_invalidated_at" TEXT, "session_epoch" integer not null default '0');
CREATE UNIQUE INDEX "users_email_unique" on "users" ("email");
CREATE INDEX "users_deactivated_at_index" on "users" ("deactivated_at");

CREATE TABLE "user_invites" ("id" integer primary key autoincrement not null, "user_id" integer not null, "token" varchar not null, "expires_at" TEXT not null, "accepted_at" TEXT, "created_at" TEXT, "updated_at" TEXT, foreign key("user_id") references "users"("id") on delete cascade);
CREATE UNIQUE INDEX "user_invites_user_id_unique" on "user_invites" ("user_id");
CREATE UNIQUE INDEX "user_invites_token_unique" on "user_invites" ("token");
CREATE INDEX "user_invites_expires_at_index" on "user_invites" ("expires_at");

CREATE TABLE "two_factor_remembered_devices" ("id" integer primary key autoincrement not null, "user_id" integer not null, "token_hash" varchar not null, "expires_at" TEXT not null, "last_used_at" TEXT, "created_at" TEXT, "updated_at" TEXT, foreign key("user_id") references "users"("id") on delete cascade);
CREATE UNIQUE INDEX "two_factor_remembered_devices_token_hash_unique" on "two_factor_remembered_devices" ("token_hash");

CREATE TABLE "memories" ("id" integer primary key autoincrement not null, "title" varchar, "content" text, "created_at" TEXT, "updated_at" TEXT, "deleted_at" TEXT, "memory_date" TEXT, "user_id" integer not null, foreign key("user_id") references users("id") on delete restrict on update no action);
CREATE INDEX "memories_memory_date_index" on "memories" ("memory_date");

CREATE TABLE "media" ("id" integer primary key autoincrement not null, "mediable_type" varchar not null, "mediable_id" integer not null, "filename" varchar not null, "original_filename" varchar not null, "mime_type" varchar not null, "size" integer not null, "path" varchar not null, "type" varchar not null, "metadata" text, "order" integer not null default '0', "created_at" TEXT, "updated_at" TEXT, "deleted_at" TEXT, "captured_at" TEXT, "processing_status" varchar not null default 'complete');
CREATE INDEX "media_mediable_type_mediable_id_index" on "media" ("mediable_type", "mediable_id");
CREATE INDEX "media_path_index" on "media" ("path");
CREATE INDEX "media_mediable_id_mediable_type_order_index" on "media" ("mediable_id", "mediable_type", "order");

CREATE TABLE "web_clippings" ("id" integer primary key autoincrement not null, "memory_id" integer not null, "url" varchar not null, "created_at" TEXT, "updated_at" TEXT, "deleted_at" TEXT, "title" varchar, "content" text, "fetch_attempts" integer not null default '0', "screenshot_attempts" integer not null default '0');

CREATE TABLE "tags" ("id" integer primary key autoincrement not null, "name" varchar not null, "slug" varchar not null, "created_at" TEXT, "updated_at" TEXT, "deleted_at" TEXT);
CREATE UNIQUE INDEX "tags_name_unique" on "tags" ("name");
CREATE UNIQUE INDEX "tags_slug_unique" on "tags" ("slug");
CREATE INDEX "tags_slug_index" on "tags" ("slug");

CREATE TABLE "memory_tag" ("id" integer primary key autoincrement not null, "memory_id" integer not null, "tag_id" integer not null, "created_at" TEXT, "updated_at" TEXT, foreign key("memory_id") references "memories"("id") on delete cascade, foreign key("tag_id") references "tags"("id") on delete cascade);
CREATE UNIQUE INDEX "memory_tag_memory_id_tag_id_unique" on "memory_tag" ("memory_id", "tag_id");
CREATE INDEX "memory_tag_tag_id_index" on "memory_tag" ("tag_id");

CREATE TABLE "children" ("id" integer primary key autoincrement not null, "name" varchar not null, "created_at" TEXT, "updated_at" TEXT, "deleted_at" TEXT);
CREATE UNIQUE INDEX "children_name_unique" on "children" ("name");

CREATE TABLE "child_memory" ("id" integer primary key autoincrement not null, "child_id" integer not null, "memory_id" integer not null, "created_at" TEXT, "updated_at" TEXT, foreign key("child_id") references "children"("id") on delete cascade, foreign key("memory_id") references "memories"("id") on delete cascade);
CREATE UNIQUE INDEX "child_memory_child_id_memory_id_unique" on "child_memory" ("child_id", "memory_id");

CREATE TABLE "upload_sessions" ("id" varchar not null, "user_id" integer not null, "original_filename" varchar not null, "mime_type" varchar not null, "total_size" integer not null, "total_chunks" integer not null, "received_chunks" integer not null default '0', "received_chunk_indices" text not null default '[]', "path" varchar, "completed_at" TEXT, "created_at" TEXT, "updated_at" TEXT, foreign key("user_id") references "users"("id") on delete cascade, primary key ("id"));
CREATE INDEX "upload_sessions_user_id_completed_at_index" on "upload_sessions" ("user_id", "completed_at");

CREATE TABLE "app_settings" ("id" integer primary key autoincrement not null, "key" varchar not null, "value" text, "created_at" TEXT, "updated_at" TEXT);
CREATE UNIQUE INDEX "app_settings_key_unique" on "app_settings" ("key");

-- Copied from 2026_04_12_025110_create_memories_fts_table.php: the rowid is
-- the memory id.
CREATE VIRTUAL TABLE memories_fts USING fts5(
    title,
    content,
    tag_names,
    clipping_urls,
    tokenize = 'porter unicode61 remove_diacritics 2'
);

-- Go tables. Their times are INTEGER Unix seconds (architecture 4.2).

-- Architecture 5.1. id_hash is SHA-256 of the cookie value.
CREATE TABLE "sessions" (
    "id_hash" BLOB NOT NULL PRIMARY KEY,
    "user_id" INTEGER,
    "auth_epoch" INTEGER NOT NULL DEFAULT 0,
    "two_factor_ok" INTEGER NOT NULL DEFAULT 0,
    "csrf_token" TEXT NOT NULL,
    "data" TEXT NOT NULL DEFAULT '{}',
    "created_at" INTEGER NOT NULL,
    "last_seen_at" INTEGER NOT NULL
) WITHOUT ROWID;
CREATE INDEX "sessions_user_id_index" ON "sessions" ("user_id");
CREATE INDEX "sessions_last_seen_at_index" ON "sessions" ("last_seen_at");

-- Architecture 11: counters, codes, markers and statuses. A NULL expires_at
-- never expires; an expired row reads as absent.
CREATE TABLE "kv" (
    "key" TEXT NOT NULL PRIMARY KEY,
    "value" TEXT NOT NULL,
    "expires_at" INTEGER
) WITHOUT ROWID;
CREATE INDEX "kv_expires_at_index" ON "kv" ("expires_at");

-- Architecture 8.1.
CREATE TABLE "jobs" (
    "id" INTEGER PRIMARY KEY,
    "kind" TEXT NOT NULL,
    "payload" TEXT NOT NULL,
    "state" TEXT NOT NULL CHECK ("state" IN ('queued', 'running', 'done', 'failed')),
    "attempts" INTEGER NOT NULL DEFAULT 0,
    "max_attempts" INTEGER NOT NULL,
    "run_after" INTEGER NOT NULL,
    "started_at" INTEGER,
    "finished_at" INTEGER,
    "last_error" TEXT,
    "created_at" INTEGER NOT NULL
);
CREATE INDEX "jobs_ready" ON "jobs" ("state", "run_after", "id");

-- Architecture 4.3: one row per applied schema file.
CREATE TABLE "schema_versions" (
    "version" INTEGER PRIMARY KEY,
    "applied_at" INTEGER NOT NULL
);
