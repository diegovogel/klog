package parity

import (
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/parity/harness"
)

// signedIn creates a user, signs a new browser in as them and returns both.
func signedIn(t *testing.T, app *harness.Instance) (*harness.Client, int64) {
	t.Helper()
	id := app.CreateUser(harness.User{Email: "ana@example.test", Password: "correct-horse"})
	c := app.NewClient(t)
	wantRedirect(t, c.Login("ana@example.test", "correct-horse"), "/")
	return c, id
}

// The plain multipart form is what a browser without JavaScript submits.
func TestMemories_FormCreatesMemoryShownInFeed(t *testing.T) {
	harness.GoFrom(t, 5)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	c, uid := signedIn(t, app)

	yesterday := time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly)
	form := url.Values{
		"title":       {"Picnic by the river"},
		"memory_date": {yesterday},
		"content":     {"Sandwiches &amp; <strong>sun</strong>."},
		"new_tags[]":  {"Outdoors"},
	}
	wantRedirect(t, c.SubmitMultipart("/memories/create", "/memories", form, nil), "/")

	feed := c.Get("/")
	wantStatus(t, feed, 200)
	wantText(t, feed, "Picnic by the river")
	wantText(t, feed, "Sandwiches & sun")
	wantText(t, feed, "Outdoors")
	// The route flashes "Memory saved." but the feed never prints it (D11).
	wantNoText(t, feed, "Memory saved.")

	// And a fixture memory written straight into the database shows the
	// same way, next to it.
	app.CreateMemory(harness.Memory{UserID: uid, Title: "Rainy walk", Content: "Puddles <em>everywhere</em>",
		Tags: []harness.Tag{{Name: "Outdoors", Slug: "outdoors"}}})
	feed = c.Get("/")
	wantText(t, feed, "Rainy walk")
	wantText(t, feed, "Puddles everywhere")
}

// selfCheckCorpus is what the fixture writer is checked against: values
// typed into the create form, and what the app stores for them.
var selfCheckCorpus = []struct {
	title, content string
	tags           []string
}{
	{"Ana's first day", "It's <em>Ana</em>'s day &amp; more", []string{"Kid's Stuff"}},
	{"Café à Zürich", "<strong>Crème brûlée</strong> at the café", []string{"Crème Brûlée", "Zürich"}},
	{"Block tags", "<p>One</p><p>Two <b>three</b></p><ul><li>four</li></ul>", []string{"Outdoors", "outdoors"}},
	{"A link", `See <a href="https://example.com/a?b=1" target="_blank" onclick="x()">this</a>`, nil},
	{"", "No title, two lines<br>second", []string{"Ünïcödé"}},
}

// The fixture writer must store exactly what the app's form stores. Two
// instances get the same corpus, one through the form and one through the
// writer, and their rows must match column for column (timestamps by
// shape). Values the form would change are refused by the writer.
func TestMemories_FixtureWriterMatchesForm(t *testing.T) {
	harness.GoFrom(t, 5)
	t.Parallel()
	start := time.Now().UTC().Truncate(time.Second)
	form := harness.New(t, harness.Options{})
	fixture := harness.New(t, harness.Options{})
	c, _ := signedIn(t, form)
	uid := fixture.CreateUser(harness.User{Email: "ana@example.test", Password: "correct-horse"})
	day := time.Now().UTC().AddDate(0, 0, -2)

	for n, entry := range selfCheckCorpus {
		values := url.Values{"title": {entry.title}, "memory_date": {day.Format(time.DateOnly)}, "content": {entry.content}}
		for _, tag := range entry.tags {
			values.Add("new_tags[]", tag)
		}
		wantRedirect(t, c.SubmitMultipart("/memories/create", "/memories", values, nil), "/")
		memoryID := n + 1
		stored := form.Rows(fmt.Sprintf("SELECT title, content FROM memories WHERE id = %d", memoryID))[0]
		title, _ := stored["title"].(string)
		content, _ := stored["content"].(string)
		var tags []harness.Tag
		for _, row := range form.Rows(fmt.Sprintf(`SELECT tags.name, tags.slug FROM tags INNER JOIN memory_tag ON tags.id = memory_tag.tag_id
			WHERE memory_tag.memory_id = %d ORDER BY memory_tag.id`, memoryID)) {
			tags = append(tags, harness.Tag{Name: row["name"].(string), Slug: row["slug"].(string)})
		}

		// What was typed is refused wherever the app changed it.
		if entry.content != content {
			_, err := fixture.Fixtures.CreateMemory(harness.Memory{UserID: uid, Title: title, Content: entry.content, Date: day})
			if err == nil || !strings.Contains(err.Error(), "sanitizer") {
				t.Errorf("corpus %d: raw content %q was not refused: %v", n, entry.content, err)
			}
		}
		for i, tag := range entry.tags {
			if i < len(tags) && tags[i].Name == tag {
				bad := harness.Tag{Name: tag, Slug: tags[i].Slug + "-x"}
				if _, err := fixture.Fixtures.CreateMemory(harness.Memory{UserID: uid, Title: title, Content: content, Date: day,
					Tags: []harness.Tag{bad}}); err == nil || !strings.Contains(err.Error(), "slug") {
					t.Errorf("corpus %d: wrong slug for %q was not refused: %v", n, tag, err)
				}
			}
		}

		id := fixture.CreateMemory(harness.Memory{UserID: uid, Title: title, Content: content, Date: day, Tags: tags})
		if id != int64(memoryID) {
			t.Fatalf("corpus %d: fixture memory id %d, form memory id %d", n, id, memoryID)
		}
	}

	// The sanitizer is not idempotent on an & in a link (D12): the stored
	// &amp; would become &amp;amp;. Such content can only come from the form.
	stored := "<a href=\"https://example.com/a?b=1&amp;c=2\">x</a>"
	if _, err := fixture.Fixtures.CreateMemory(harness.Memory{UserID: uid, Content: stored, Date: day}); err == nil {
		t.Errorf("content %q was accepted; the form could never store it", stored)
	}

	for _, q := range []string{
		"SELECT * FROM memories ORDER BY id",
		"SELECT * FROM tags ORDER BY id",
		"SELECT * FROM memory_tag ORDER BY id",
		"SELECT rowid, * FROM memories_fts ORDER BY rowid",
	} {
		end := time.Now().UTC()
		got, want := harness.NormalizeRows(t, fixture.Rows(q), start, end), harness.NormalizeRows(t, form.Rows(q), start, end)
		if len(want) == 0 {
			t.Errorf("%s: the form wrote no rows", q)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s\nfixture: %v\nform:    %v", q, got, want)
		}
	}
}
