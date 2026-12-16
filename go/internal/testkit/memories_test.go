package testkit_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// fakeTB records the errors and cleanups of an app built on it, so a test
// can run the cleanups itself and see what they report.
type fakeTB struct {
	testing.TB
	cleanups []func()
	errors   []string
}

func (f *fakeTB) Helper()           {}
func (f *fakeTB) Cleanup(fn func()) { f.cleanups = append(f.cleanups, fn) }
func (f *fakeTB) Errorf(format string, args ...any) {
	f.errors = append(f.errors, fmt.Sprintf(format, args...))
}
func (f *fakeTB) Error(args ...any) { f.errors = append(f.errors, fmt.Sprint(args...)) }

func (f *fakeTB) runCleanups() {
	for i := len(f.cleanups) - 1; i >= 0; i-- {
		f.cleanups[i]()
	}
}

func TestTestkit_StaleIndexFailsCleanup(t *testing.T) {
	for _, c := range []struct {
		name         string
		drift, allow bool
		want         string
	}{
		{"in step", false, false, ""},
		{"stale", true, false, "memory 2 has no search row"},
		{"stale but allowed", true, true, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := &fakeTB{TB: t}
			a := testkit.New(f)
			a.CreateMemory(f, testkit.Title("One"))
			m := a.CreateMemory(f, testkit.Title("Two"))
			if c.drift {
				err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
					_, err := tx.ExecContext(tx.Context(), `DELETE FROM memories_fts WHERE rowid = ?`, m.ID)
					return err
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			if c.allow {
				testkit.AllowStaleIndex(f)
			}
			f.runCleanups()
			switch {
			case c.want == "" && len(f.errors) > 0:
				t.Errorf("cleanup reported %q", f.errors)
			case c.want != "" && (len(f.errors) != 1 || !strings.Contains(f.errors[0], c.want) || !strings.Contains(f.errors[0], "AllowStaleIndex")):
				t.Errorf("cleanup reported %q, want one error naming %q", f.errors, c.want)
			}
		})
	}
}

// driftIndex removes a memory's search row behind the store's back.
func driftIndex(t *testing.T, a *testkit.App, id int64) {
	t.Helper()
	err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		_, err := tx.ExecContext(tx.Context(), `DELETE FROM memories_fts WHERE rowid = ?`, id)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestTestkit_AllowStaleIndexCoversEveryAppOfTheTest(t *testing.T) {
	for _, before := range []bool{false, true} {
		t.Run(fmt.Sprintf("allowed before New: %v", before), func(t *testing.T) {
			f := &fakeTB{TB: t}
			if before {
				testkit.AllowStaleIndex(f)
			}
			first, second := testkit.New(f), testkit.New(f)
			driftIndex(t, first, first.CreateMemory(f).ID)
			driftIndex(t, second, second.CreateMemory(f).ID)
			if !before {
				testkit.AllowStaleIndex(f)
			}
			f.runCleanups()
			if len(f.errors) > 0 {
				t.Errorf("cleanup reported %q", f.errors)
			}

			// The allowance ends with the test: an app built on the same
			// TB afterwards is checked again.
			f.cleanups, f.errors = nil, nil
			again := testkit.New(f)
			driftIndex(t, again, again.CreateMemory(f).ID)
			f.runCleanups()
			if len(f.errors) != 1 || !strings.Contains(f.errors[0], "has no search row") {
				t.Errorf("after the test ended, cleanup reported %q, want the drift", f.errors)
			}
		})
	}
}

func TestCreateMemory_Options(t *testing.T) {
	a := testkit.New(t)
	ctx := context.Background()
	author := a.CreateUser(t, "author@example.test", store.RoleMember)
	sun := a.CreateTag(t, "Sun", "sun", true)
	m := a.CreateMemory(t, testkit.Title(""), testkit.Content("<p>raw <b>kept</b></p>"), testkit.MemoryDate("2025-02-03"),
		testkit.Author(author.ID), testkit.TagPairs("Rain", "rain", "sunny", "sun", "Rain", "rain"), testkit.Children("Zed", "Amy", "Zed"))
	if m.Title.Valid || m.Content.V != "<p>raw <b>kept</b></p>" || m.MemoryDate.V != "2025-02-03" || m.UserID != author.ID || m.DeletedAt.Valid {
		t.Errorf("memory %+v", m)
	}
	d, err := store.LoadCardData(ctx, a.Store.Read(), []store.Memory{m})
	if err != nil {
		t.Fatal(err)
	}
	// The existing (trashed) "sun" is reused, not created again; trashed
	// tags stay off the card.
	if tags := d.Tags[m.ID]; len(tags) != 1 || tags[0].Name != "Rain" {
		t.Errorf("tags %+v", tags)
	}
	if ids, _ := store.MemoryTagIDs(ctx, a.Store.Read(), m.ID); len(ids) != 2 || ids[0] != sun.ID {
		t.Errorf("pivoted tags %v", ids)
	}
	if ch := d.Children[m.ID]; len(ch) != 2 || ch[0].Name != "Zed" || ch[1].Name != "Amy" {
		t.Errorf("children %+v", ch)
	}
	again := a.CreateMemory(t, testkit.Children("Amy"), testkit.Trashed())
	if !again.DeletedAt.Valid || again.UserID == author.ID {
		t.Errorf("trashed memory with a default author: %+v", again)
	}
	if def := a.CreateMemory(t); def.Title.V != "Test Memory" || def.Content.Valid || def.MemoryDate.V != "2026-01-14 00:00:00" {
		t.Errorf("defaults %+v", def)
	}
}

func TestCreateMedia_Kinds(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	for _, c := range []struct {
		opts   []testkit.MediaOption
		mime   string
		typ    store.MediaType
		status store.ProcessingStatus
	}{
		{nil, "image/jpeg", store.MediaImage, store.ProcessingComplete},
		{[]testkit.MediaOption{testkit.MediaVideo()}, "video/quicktime", store.MediaVideo, store.ProcessingComplete},
		{[]testkit.MediaOption{testkit.MediaAudio(), testkit.MediaFailed()}, "audio/mp4", store.MediaAudio, store.ProcessingFailed},
		{[]testkit.MediaOption{testkit.MediaHEIC()}, "image/heic", store.MediaImage, store.ProcessingPending},
		{[]testkit.MediaOption{testkit.MediaMOV(), testkit.MediaProcessing()}, "video/quicktime", store.MediaVideo, store.ProcessingProcessing},
	} {
		got := a.CreateMedia(t, store.MediableMemory, m.ID, c.opts...)
		if got.MimeType != c.mime || got.Type != c.typ || got.ProcessingStatus != c.status || got.MediableType != store.MediableMemory ||
			got.MediableID != m.ID || !strings.HasPrefix(got.Path, "uploads/2026/01/"+got.Filename+".") {
			t.Errorf("media %+v", got)
		}
	}
	got := a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaOrder(3), testkit.MediaTrashed())
	if got.Order != 3 || !got.DeletedAt.Valid {
		t.Errorf("ordered, trashed media %+v", got)
	}
	c := a.CreateClipping(t, m.ID, "https://example.com/", testkit.ClippingTitle("Example"), testkit.ClippingContent("<p>x</p>"))
	if c.Title.V != "Example" || c.Content.V != "<p>x</p>" || c.DeletedAt.Valid {
		t.Errorf("clipping %+v", c)
	}
	if c := a.CreateClipping(t, m.ID, "https://example.org/", testkit.ClippingTrashed()); !c.DeletedAt.Valid || c.Title.Valid {
		t.Errorf("trashed clipping %+v", c)
	}
	row, _, err := store.SearchRowByID(context.Background(), a.Store.Read(), m.ID)
	if err != nil || row.ClippingURLs.V != "https://example.com/" {
		t.Errorf("search row %+v, %v", row, err)
	}
}

func TestFailInserts_FailsUntilTheTestEnds(t *testing.T) {
	f := &fakeTB{TB: t}
	a := testkit.New(f)
	m := a.CreateMemory(f)
	a.FailInserts(f, "web_clippings")
	add := func() error {
		return a.Store.Write(context.Background(), func(tx *store.Tx) error {
			_, err := store.AddClipping(tx.Context(), tx, m.ID, "https://example.com/", a.Clock().Now())
			return err
		})
	}
	if err := add(); err == nil || !strings.Contains(err.Error(), "testkit: inserts into web_clippings fail") {
		t.Errorf("insert while failing: %v", err)
	}
	// The trigger goes in the test's cleanup, before the index check.
	f.cleanups[len(f.cleanups)-1]()
	if err := add(); err != nil {
		t.Errorf("insert after the cleanup: %v", err)
	}
	f.runCleanups()
	if len(f.errors) > 0 {
		t.Errorf("cleanups reported %q", f.errors)
	}
}
