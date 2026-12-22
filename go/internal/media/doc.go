// Package media is the uploaded-file side of memories: the supported MIME
// types (app/Enums/MimeType.php), what PHP's finfo detects in a file's bytes
// (Sniff), the extension a stored file gets (GuessExtension), and moving a
// spooled file into media/uploads/ through the data folder's *os.Root
// (Place), and removing files under media/ and chunks/ beside a media
// backup (Removals). Phase 6 adds conversion and serving.
//
// The MIME table, Sniff, GuessExtension and the paths Place gives are pinned
// by testdata/golden/mimetypes.json; Place's and Removals' refusals and file
// modes by their own tests.
package media
