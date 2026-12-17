package web_test

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/testkit"
)

// Ports of MemoryTaggingTest's create form and store tests (the card tests
// are in memory_card_test.go).

// memoryTagNames lists the names of a memory's tags, sorted.
func memoryTagNames(t *testing.T, a *testkit.App, memoryID int64) []string {
	t.Helper()
	return queryStrings(t, a, `SELECT tags.name FROM tags JOIN memory_tag ON memory_tag.tag_id = tags.id
		WHERE memory_tag.memory_id = ? ORDER BY tags.name`, memoryID)
}

func TestMemoryTagging_MemoryTagging_ShowsTheTagInputOnTheCreateForm(t *testing.T) {
	_, cl, _ := storeApp(t)
	cl.Get("/memories/create").Status(200).Contains("Tags").Contains("data-tag-input")
}

func TestMemoryTagging_MemoryTagging_ShowsExistingTagsInTheDatalist(t *testing.T) {
	a, cl, _ := storeApp(t)
	coffee := a.CreateTag(t, "coffee", "coffee", false)
	park := a.CreateTag(t, "park", "park", false)
	a.CreateTag(t, "gone", "gone", true)
	body := cl.Get("/memories/create").Status(200).Text()
	for _, tag := range []struct {
		id   int64
		name string
	}{{coffee.ID, "coffee"}, {park.ID, "park"}} {
		if !strings.Contains(body, fmt.Sprintf(`<option value="%s" data-tag-id="%d">`, tag.name, tag.id)) {
			t.Errorf("no datalist option for %s", tag.name)
		}
	}
	if strings.Contains(body, "gone") {
		t.Error("a trashed tag is offered")
	}
}

func TestMemoryTagging_MemoryTagging_StoresAMemoryWithExistingTags(t *testing.T) {
	a, cl, _ := storeApp(t)
	coffee := a.CreateTag(t, "coffee", "coffee", false)
	park := a.CreateTag(t, "park", "park", false)
	cl.Post("/memories", url.Values{"title": {"Morning walk"}, "memory_date": {storeDate},
		"tags[]": {fmt.Sprint(coffee.ID), fmt.Sprint(park.ID)}}).RedirectsTo("/")
	if got := memoryTagNames(t, a, soleMemory(t, a).ID); !slices.Equal(got, []string{"coffee", "park"}) {
		t.Errorf("tags %q", got)
	}
}

func TestMemoryTagging_MemoryTagging_StoresAMemoryWithNewTags(t *testing.T) {
	a, cl, _ := storeApp(t)
	cl.Post("/memories", url.Values{"title": {"Beach day"}, "memory_date": {storeDate}, "new_tags[]": {"sunset", "ocean"}}).RedirectsTo("/")
	if got := memoryTagNames(t, a, soleMemory(t, a).ID); !slices.Equal(got, []string{"ocean", "sunset"}) {
		t.Errorf("tags %q", got)
	}
	if n := countRows(t, a, `SELECT count(*) FROM tags`); n != 2 {
		t.Errorf("%d tags", n)
	}
}

func TestMemoryTagging_MemoryTagging_StoresAMemoryWithBothExistingAndNewTags(t *testing.T) {
	a, cl, _ := storeApp(t)
	coffee := a.CreateTag(t, "coffee", "coffee", false)
	cl.Post("/memories", url.Values{"title": {"Cafe visit"}, "memory_date": {storeDate},
		"tags[]": {fmt.Sprint(coffee.ID)}, "new_tags[]": {"latte"}}).RedirectsTo("/")
	if got := memoryTagNames(t, a, soleMemory(t, a).ID); !slices.Equal(got, []string{"coffee", "latte"}) {
		t.Errorf("tags %q", got)
	}
}

func TestMemoryTagging_MemoryTagging_StoresAMemoryWithoutAnyTags(t *testing.T) {
	a, cl, _ := storeApp(t)
	cl.Post("/memories", url.Values{"title": {"No tags"}, "memory_date": {storeDate}}).RedirectsTo("/")
	if got := memoryTagNames(t, a, soleMemory(t, a).ID); len(got) != 0 {
		t.Errorf("tags %q", got)
	}
}

func TestMemoryTagging_MemoryTagging_RejectsInvalidTagIDs(t *testing.T) {
	a, cl, _ := storeApp(t)
	cl.Post("/memories", url.Values{"title": {"Bad ID"}, "memory_date": {storeDate}, "tags[]": {"999"}}).SessionHasErrors("default", "tags.0")
	if n := memoryCount(t, a); n != 0 {
		t.Errorf("%d memories", n)
	}
}

func TestMemoryTagging_MemoryTagging_RejectsSoftDeletedTagIDs(t *testing.T) {
	a, cl, _ := storeApp(t)
	tag := a.CreateTag(t, "coffee", "coffee", true)
	cl.Post("/memories", url.Values{"title": {"Deleted tag"}, "memory_date": {storeDate}, "tags[]": {fmt.Sprint(tag.ID)}}).
		SessionHasErrors("default", "tags.0")
	if n := memoryCount(t, a); n != 0 {
		t.Errorf("%d memories", n)
	}
}

func TestMemoryTagging_MemoryTagging_RejectsNewTagNamesExceeding100Characters(t *testing.T) {
	_, cl, _ := storeApp(t)
	cl.Post("/memories", url.Values{"title": {"Long tag"}, "memory_date": {storeDate}, "new_tags[]": {strings.Repeat("a", 101)}}).
		SessionHasErrors("default", "new_tags.0")
}

func TestMemoryTagging_MemoryTagging_DoesNotDuplicateExistingTagsWhenCreatingViaNewTags(t *testing.T) {
	a, cl, _ := storeApp(t)
	a.CreateTag(t, "coffee", "coffee", false)
	cl.Post("/memories", url.Values{"title": {"Duplicate test"}, "memory_date": {storeDate}, "new_tags[]": {"coffee"}}).RedirectsTo("/")
	if n := countRows(t, a, `SELECT count(*) FROM tags`); n != 1 {
		t.Errorf("%d tags", n)
	}
	if got := memoryTagNames(t, a, soleMemory(t, a).ID); !slices.Equal(got, []string{"coffee"}) {
		t.Errorf("tags %q", got)
	}
}

func TestMemoryTagging_MemoryTagging_TreatsTagsWithDifferentCasingAsTheSameTag(t *testing.T) {
	a, cl, _ := storeApp(t)
	a.CreateTag(t, "Coffee", "coffee", false)
	cl.Post("/memories", url.Values{"title": {"Case test"}, "memory_date": {storeDate}, "new_tags[]": {"coffee"}}).RedirectsTo("/")
	if n := countRows(t, a, `SELECT count(*) FROM tags`); n != 1 {
		t.Errorf("%d tags", n)
	}
	if got := memoryTagNames(t, a, soleMemory(t, a).ID); !slices.Equal(got, []string{"Coffee"}) {
		t.Errorf("tags %q", got)
	}
}

func TestMemoryTagging_MemoryTagging_PreservesNewTagsAfterValidationFailure(t *testing.T) {
	_, cl, _ := storeApp(t)
	cl.Post("/memories", url.Values{"title": {strings.Repeat("a", 256)}, "memory_date": {storeDate}, "new_tags[]": {"sunset", "beach"}},
		fromCreate...).RedirectsTo("/memories/create").SessionHasErrors("default", "title")
	cl.Get("/memories/create").Status(200).Contains("sunset").Contains("beach")
}

func TestMemoryTagging_MemoryTagging_RestoresASoftDeletedTagWhenSubmittedAsNewTags(t *testing.T) {
	a, cl, _ := storeApp(t)
	a.CreateTag(t, "coffee", "coffee", true)
	cl.Post("/memories", url.Values{"title": {"Restore test"}, "memory_date": {storeDate}, "new_tags[]": {"coffee"}}).RedirectsTo("/")
	if got := queryStrings(t, a, `SELECT name FROM tags WHERE deleted_at IS NULL`); !slices.Equal(got, []string{"coffee"}) {
		t.Errorf("live tags %q", got)
	}
	if n := countRows(t, a, `SELECT count(*) FROM tags`); n != 1 {
		t.Errorf("%d tags", n)
	}
	if got := memoryTagNames(t, a, soleMemory(t, a).ID); !slices.Equal(got, []string{"coffee"}) {
		t.Errorf("tags %q", got)
	}
}
