// Package harness starts the app under test as a separate process and gives
// parity tests the only handles they may use: HTTP through a cookie-jar
// client, the app's SQLite file through a fixture writer, an SMTP sink, and an
// allowlist of console commands.
//
// Two targets exist, picked with -target: "php" runs the Laravel checkout under
// `php -S` with an environment that moves every read and write out of the
// checkout, and "go" runs the binary built from cmd/klog. Each test gets its
// own instance (folder, database, mailbox, port), so tests run in parallel and
// nothing is reset between them.
//
// URLs the app writes are compared and followed by path and query only
// (Instance.LocalPath, Client.GetURL, Response.Location): PHP mails links
// with the port of the request, Go with KLOG_URL, which has none.
//
// Every test package that uses the harness must call Main from TestMain: it
// removes the per-process template folder when the tests end. A watchdog
// process removes it too when the test binary is killed.
package harness
