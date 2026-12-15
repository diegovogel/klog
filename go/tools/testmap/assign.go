package main

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/diegovogel/klog/tools/internal/phptests"
)

// The first testmap.tsv: every PHP test gets a row. A few are dropped or
// already covered by the parity suite; the rest are `pending` with the plan
// phase whose PR ports them (the phase that builds the code they test).
// `testmap init` writes it once; from then on phase PRs edit the file.

// fileRule assigns every test of the PHP files whose path (under tests/,
// without .php) matches.
type fileRule struct {
	match func(path string) bool
	kind  string
	note  string // the phase for pending, the reason for dropped
}

func is(names ...string) func(string) bool {
	return func(p string) bool {
		for _, n := range names {
			if p == n {
				return true
			}
		}
		return false
	}
}

func under(prefix string) func(string) bool {
	return func(p string) bool { return strings.HasPrefix(p, prefix) }
}

func pending(phase int, m func(string) bool) fileRule {
	return fileRule{match: m, kind: KindPending, note: strconv.Itoa(phase)}
}

func dropped(reason string, m func(string) bool) fileRule {
	return fileRule{match: m, kind: KindDropped, note: reason}
}

// rowRules come before file rules: single tests with their own row.
var rowRules = map[string]Row{
	"tests/Feature/ExampleTest.php\t\tthe application redirects guests to login": {
		Kind: KindParity, Target: "parity.TestFoundation_GuestOnHomeRedirectsToLogin"},
	"tests/Feature/ExampleTest.php\t\tthe application returns a successful response for authenticated users": {
		Kind: KindParity, Target: "parity.TestAuth_SignedInUserGetsHome"},
	// The rest of this file tests the install job (planned difference 2),
	// but this one tests the enable switch's default, which stays.
	"tests/Feature/Settings/InstallPreservesAdminFlagTest.php\t\tit a fresh install still ends up effectively enabled via isEnabled_ default": {
		Kind: KindPending, Note: "8"},
}

// fileRules are tried in order; the first match wins.
var fileRules = []fileRule{
	// Architecture 13.4 drops.
	dropped("no behavior: it asserts true", is("Unit/ExampleTest")),
	dropped("planned difference 1", is("Feature/Commands/InstallAuthenticatorTest", "Feature/Commands/UninstallAuthenticatorTest")),
	dropped("planned difference 2", is(
		"Feature/Commands/InstallClippingScreenshotsTest",
		"Feature/Commands/UninstallClippingScreenshotsTest",
		"Feature/Settings/InstallPreservesAdminFlagTest",
		"Feature/Settings/InstallRollbackTest",
		"Feature/Settings/UninstallClearsScreenshotFlagTest",
		"Feature/Settings/ScreenshotIsInstalledChecksPuppeteerTest",
	)),

	// Phase 3, foundation: config, database and schema, assets, headers,
	// health check, PWA routes.
	pending(3, is(
		"Feature/AppSettingModelTest",
		"Feature/AssetManifestTest",
		"Feature/AssetRouteTest",
		"Feature/FrontendSourceTest",
		"Feature/HttpHelperTest",
		"Feature/HealthCheckTest",
		"Feature/PwaTest",
		"Feature/SecurityHeadersTest",
		"Feature/StripWebClippingAttributesMigrationTest",
	)),

	// Phase 4, auth: login, session epoch, deactivation, 2FA, invites, user
	// subcommands.
	pending(4, under("Feature/Auth/")),
	pending(4, is(
		"Feature/AuthTest",
		"Feature/TwoFactorChallengeTest",
		"Feature/TwoFactorServiceTest",
		"Feature/UserRoleTest",
		"Feature/Commands/UserCommandsTest",
		"Feature/Settings/SessionEpochInvalidationTest",
		"Feature/Settings/SameSecondInvalidationTest",
		"Feature/Settings/SameSecondLoginAfterInvalidationTest",
		"Feature/Settings/DeactivationEnforcementTest",
		"Feature/Settings/DeactivateCyclesRememberTokenTest",
		"Feature/Settings/TwoFactorChallengeRespectsConfiguredExpirationTest",
	)),
	pending(4, under("Feature/Settings/Invite")),

	// Phase 5, memories: feed, create, delete, tags, children, sanitizer,
	// memory card.
	pending(5, is(
		"Feature/CreateMemoryTest",
		"Feature/StoreMemoryRequestTest",
		"Feature/MemoryDeletionTest",
		"Feature/MemoryModelTest",
		"Feature/MemoryTaggingTest",
		"Feature/MemoryChildTaggingTest",
		"Feature/TagModelTest",
		"Feature/ChildModelTest",
		"Feature/MemoryCardAuthorEagerLoadingTest",
		"Feature/Commands/DeleteMemoriesTest",
		"Unit/HtmlSanitizerTest",
	)),

	// Phase 6, media.
	pending(6, is(
		"Feature/ChunkedUploadTest",
		"Feature/MediaControllerTest",
		"Feature/MediaOptimizationServiceTest",
		"Feature/MediaStorageServiceTest",
		"Feature/OptimizeMediaJobTest",
		"Feature/UploadCleanupTest",
		"Feature/MemoryCardProcessingTest",
		"Unit/MimeTypeTest",
	)),

	// Phase 7, search.
	pending(7, is(
		"Feature/SearchControllerTest",
		"Feature/SearchIndexerTest",
		"Feature/SearchServiceTest",
		"Feature/Commands/ReindexSearchCommandTest",
	)),

	// Phase 8, web clippings: URL check, host validation, content fetch,
	// screenshots. The screenshot settings tests that remain (operation
	// reservation, stuck jobs, the toggle) wait for planned difference 2's
	// design in this phase, which may drop more of them.
	pending(8, is(
		"Feature/UrlCheckControllerTest",
		"Feature/PublicHttpClientTest",
		"Feature/WebClippingContentServiceTest",
		"Feature/WebClippingModelTest",
		"Feature/Commands/FetchClippingContentTest",
		"Feature/Commands/ScreenshotClippingsTest",
		"Feature/Commands/VerifyScreenshotPipelineTest",
		"Feature/ScreenshotProxyTest",
		"Feature/ScreenshotServiceTest",
		"Feature/MemoryCardScreenshotTest",
		"Unit/HostValidatorTest",
	)),
	pending(8, under("Feature/Settings/Screenshot")),

	// Phase 9, settings and admin.
	pending(9, is(
		"Feature/TwoFactorSettingsTest",
		"Feature/Settings/AccountSettingsTest",
		"Feature/Settings/AppSettingsTest",
		"Feature/Settings/UserManagementTest",
		"Feature/Settings/RoleChangeOnDeactivatedAdminTest",
		"Feature/Settings/FormErrorIsolationTest",
		"Feature/Settings/SettingsErrorRenderingTest",
		"Feature/Settings/PasswordChangeRevokesOtherSessionsTest",
	)),
	pending(9, under("Feature/Settings/LogOutOtherDevices")),

	// Phase 10, operations: error mail, maintainer resolution, demo mode,
	// seeding.
	pending(10, under("Feature/Seeders/")),
	pending(10, under("Feature/Maintainer")),
	pending(10, is(
		"Feature/EmailLogHandlerTest",
		"Feature/ErrorOccurredMailTest",
		"Feature/DemoModeTest",
		"Feature/DemoSeederTest",
	)),
}

// Assign builds the first rows. Every PHP test file must match a rule.
func Assign(tests []phptests.PHPTest) ([]Row, error) {
	var rows []Row
	for _, t := range tests {
		r := Row{File: t.File, Describe: t.Describe, It: t.It}
		if special, ok := rowRules[t.Key()]; ok {
			r.Kind, r.Target, r.Note = special.Kind, special.Target, special.Note
			rows = append(rows, r)
			continue
		}
		path := strings.TrimSuffix(strings.TrimPrefix(t.File, "tests/"), ".php")
		matched := false
		for _, rule := range fileRules {
			if rule.match(path) {
				r.Kind, r.Note = rule.kind, rule.note
				matched = true
				break
			}
		}
		if !matched {
			return nil, fmt.Errorf("no phase rule for %s: add one to tools/testmap/assign.go", t.File)
		}
		rows = append(rows, r)
	}
	return rows, nil
}

const tsvPreamble = `# testmap.tsv: one row per PHP test (one per Pest it or test; dataset cases share their row).
# Architecture 13.4. Columns: php_file, describe (levels joined with " → "), it, kind, target, note.
# Kinds: go (target: <package folder under go/>.<TestName>, the name skeleton prints), parity (target:
# parity.<TestName>), golden (target: <file under testdata/golden/>#<case>), dropped (note: the reason),
# pending (note: the plan phase).
# pending rows are the tests no phase has ported yet. Each is assigned to the phase that builds the
# code it tests (go-port.md, "Phases"): 3 foundation, 4 auth, 5 memories, 6 media, 7 search,
# 8 web clippings, 9 settings and admin, 10 operations. A phase's PR replaces its pending rows;
# the gate fails while a row is pending for a phase at or below parity/GO_PHASE.
# The screenshot settings tests left pending under 8 wait for planned difference 2's design.
# Checked by: go run ./tools/testmap check (and TestTestmap_Complete in go test ./...).
`

// FormatTSV writes rows with the preamble and header.
func FormatTSV(rows []Row) (string, error) {
	var b strings.Builder
	b.WriteString(tsvPreamble)
	b.WriteString(header + "\n")
	for _, r := range rows {
		fields := []string{r.File, r.Describe, r.It, r.Kind, r.Target, r.Note}
		for _, f := range fields {
			if strings.ContainsAny(f, "\t\n\r") {
				return "", fmt.Errorf("%s / %s: a field contains a tab or newline", r.File, r.It)
			}
		}
		b.WriteString(strings.Join(fields, "\t") + "\n")
	}
	return b.String(), nil
}
