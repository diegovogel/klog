package importer

// laravelMigrations is every migration of the Laravel app, in order. `klog
// import-laravel` refuses a source whose migrations table lacks any of them:
// the Go schema starts from Laravel's final schema, so a data migration
// Laravel has not run (2026_12_14_234722_strip_attributes_from_web_clipping_content, for
// one) would never run. TestLaravelMigrations_MatchSchemaGolden keeps it equal
// to testdata/golden/schema.json.
var laravelMigrations = []string{
	"0001_01_01_000000_create_users_table",
	"0001_01_01_000001_create_cache_table",
	"0001_01_01_000002_create_jobs_table",
	"2026_01_20_181957_create_media_table",
	"2026_01_22_021702_create_memories_table",
	"2026_01_22_195311_create_web_clippings_table",
	"2026_01_24_020934_create_tags_table",
	"2026_01_24_021810_create_memory_tag_table",
	"2026_01_28_035600_drop_type_column_from_memories_table",
	"2026_02_13_022708_add_captured_at_to_media",
	"2026_02_13_023826_add_memory_date_to_memories",
	"2026_02_21_040311_add_content_columns_to_web_clippings_table",
	"2026_02_27_034008_create_app_settings_table",
	"2026_03_07_022824_add_two_factor_columns_to_users_table",
	"2026_03_13_010000_create_upload_sessions_table",
	"2026_03_14_051720_add_processing_status_to_media_table",
	"2026_03_28_162128_create_child_memory_table",
	"2026_03_28_162128_create_children_table",
	"2026_04_12_020118_add_user_id_to_memories_table",
	"2026_04_12_025110_create_memories_fts_table",
	"2026_04_17_023554_create_two_factor_remembered_devices_table",
	"2026_04_17_025601_add_role_to_users_table",
	"2026_04_25_000752_add_deactivated_at_to_users_table",
	"2026_04_25_000752_create_user_invites_table",
	"2026_04_25_013217_add_session_invalidated_at_to_users_table",
	"2026_12_14_234722_strip_attributes_from_web_clipping_content",
	"2026_12_16_110115_add_session_epoch_to_users_table",
}
