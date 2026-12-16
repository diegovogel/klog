package web_test

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/testkit"
)

// Ports of MemoryChildTaggingTest's create form and store tests (the card
// tests are in memory_card_test.go).

// memoryChildNames lists the names of a memory's children, sorted.
func memoryChildNames(t *testing.T, a *testkit.App, memoryID int64) []string {
	t.Helper()
	return queryStrings(t, a, `SELECT children.name FROM children JOIN child_memory ON child_memory.child_id = children.id
		WHERE child_memory.memory_id = ? ORDER BY children.name`, memoryID)
}

func TestMemoryChildTagging_ChildTagging_ShowsTheChildSelectorOnTheCreateForm(t *testing.T) {
	_, cl, _ := storeApp(t)
	cl.Get("/memories/create").Status(200).Contains("Children").Contains("data-child-selector")
}

func TestMemoryChildTagging_ChildTagging_ShowsExistingChildrenAsOptionsOnTheCreateForm(t *testing.T) {
	a, cl, _ := storeApp(t)
	emma := a.CreateChild(t, "Emma", false)
	liam := a.CreateChild(t, "Liam", false)
	a.CreateChild(t, "Gone", true)
	body := cl.Get("/memories/create").Status(200).Contains("Emma").Contains("Liam").Text()
	for _, c := range []struct {
		id   int64
		name string
	}{{emma.ID, "Emma"}, {liam.ID, "Liam"}} {
		if !strings.Contains(body, fmt.Sprintf(`name="children[]"
                        value="%d"`, c.id)) {
			t.Errorf("no checkbox for %s", c.name)
		}
	}
	if strings.Contains(body, "Gone") {
		t.Error("a trashed child is offered")
	}
}

func TestMemoryChildTagging_ChildTagging_StoresAMemoryWithExistingChildren(t *testing.T) {
	a, cl, _ := storeApp(t)
	emma := a.CreateChild(t, "Emma", false)
	liam := a.CreateChild(t, "Liam", false)
	cl.Post("/memories", url.Values{"title": {"Park day"}, "memory_date": {storeDate},
		"children[]": {fmt.Sprint(emma.ID), fmt.Sprint(liam.ID)}}).RedirectsTo("/")
	if got := memoryChildNames(t, a, soleMemory(t, a).ID); !slices.Equal(got, []string{"Emma", "Liam"}) {
		t.Errorf("children %q", got)
	}
}

func TestMemoryChildTagging_ChildTagging_StoresAMemoryWithNewChildren(t *testing.T) {
	a, cl, _ := storeApp(t)
	cl.Post("/memories", url.Values{"title": {"First day"}, "memory_date": {storeDate}, "new_children[]": {"Sophie", "Noah"}}).RedirectsTo("/")
	if got := memoryChildNames(t, a, soleMemory(t, a).ID); !slices.Equal(got, []string{"Noah", "Sophie"}) {
		t.Errorf("children %q", got)
	}
	if n := countRows(t, a, `SELECT count(*) FROM children`); n != 2 {
		t.Errorf("%d children", n)
	}
}

func TestMemoryChildTagging_ChildTagging_StoresAMemoryWithBothExistingAndNewChildren(t *testing.T) {
	a, cl, _ := storeApp(t)
	emma := a.CreateChild(t, "Emma", false)
	cl.Post("/memories", url.Values{"title": {"Family outing"}, "memory_date": {storeDate},
		"children[]": {fmt.Sprint(emma.ID)}, "new_children[]": {"Liam"}}).RedirectsTo("/")
	if got := memoryChildNames(t, a, soleMemory(t, a).ID); !slices.Equal(got, []string{"Emma", "Liam"}) {
		t.Errorf("children %q", got)
	}
}

func TestMemoryChildTagging_ChildTagging_StoresAMemoryWithoutAnyChildren(t *testing.T) {
	a, cl, _ := storeApp(t)
	cl.Post("/memories", url.Values{"title": {"Solo adventure"}, "memory_date": {storeDate}}).RedirectsTo("/")
	if got := memoryChildNames(t, a, soleMemory(t, a).ID); len(got) != 0 {
		t.Errorf("children %q", got)
	}
}

func TestMemoryChildTagging_ChildTagging_RejectsInvalidChildIDs(t *testing.T) {
	a, cl, _ := storeApp(t)
	cl.Post("/memories", url.Values{"title": {"Bad ID"}, "memory_date": {storeDate}, "children[]": {"999"}}).
		SessionHasErrors("default", "children.0")
	if n := memoryCount(t, a); n != 0 {
		t.Errorf("%d memories", n)
	}
}

func TestMemoryChildTagging_ChildTagging_RejectsNewChildNamesExceeding100Characters(t *testing.T) {
	_, cl, _ := storeApp(t)
	cl.Post("/memories", url.Values{"title": {"Long name"}, "memory_date": {storeDate}, "new_children[]": {strings.Repeat("a", 101)}}).
		SessionHasErrors("default", "new_children.0")
}

func TestMemoryChildTagging_ChildTagging_DoesNotDuplicateExistingChildrenWhenCreatingViaNewChildren(t *testing.T) {
	a, cl, _ := storeApp(t)
	a.CreateChild(t, "Emma", false)
	cl.Post("/memories", url.Values{"title": {"Duplicate test"}, "memory_date": {storeDate}, "new_children[]": {"Emma"}}).RedirectsTo("/")
	if n := countRows(t, a, `SELECT count(*) FROM children`); n != 1 {
		t.Errorf("%d children", n)
	}
	if got := memoryChildNames(t, a, soleMemory(t, a).ID); !slices.Equal(got, []string{"Emma"}) {
		t.Errorf("children %q", got)
	}
}

func TestMemoryChildTagging_ChildTagging_RestoresASoftDeletedChildWhenSubmittedAsNewChildren(t *testing.T) {
	a, cl, _ := storeApp(t)
	a.CreateChild(t, "Emma", true)
	cl.Post("/memories", url.Values{"title": {"Restore test"}, "memory_date": {storeDate}, "new_children[]": {"Emma"}}).RedirectsTo("/")
	if got := queryStrings(t, a, `SELECT name FROM children WHERE deleted_at IS NULL`); !slices.Equal(got, []string{"Emma"}) {
		t.Errorf("live children %q", got)
	}
	if n := countRows(t, a, `SELECT count(*) FROM children`); n != 1 {
		t.Errorf("%d children", n)
	}
	if got := memoryChildNames(t, a, soleMemory(t, a).ID); !slices.Equal(got, []string{"Emma"}) {
		t.Errorf("children %q", got)
	}
}

func TestMemoryChildTagging_ChildTagging_PreservesNewChildrenAfterValidationFailure(t *testing.T) {
	_, cl, _ := storeApp(t)
	cl.Post("/memories", url.Values{"title": {strings.Repeat("a", 256)}, "memory_date": {storeDate}, "new_children[]": {"Sophie", "Noah"}},
		fromCreate...).RedirectsTo("/memories/create").SessionHasErrors("default", "title")
	cl.Get("/memories/create").Status(200).Contains("Sophie").Contains("Noah")
}
