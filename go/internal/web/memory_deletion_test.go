package web_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"testing"

	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
	"github.com/diegovogel/klog/internal/web"
)

// Ports of tests/Feature/MemoryDeletionTest.php.

// countRows runs a SELECT count(*) on the app's database.
func countRows(t *testing.T, a *testkit.App, query string, args ...any) int {
	t.Helper()
	var n int
	if err := a.Store.Read().QueryRowContext(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

// memoryPath is route('memories.destroy', $id).
func memoryPath(id int64) string { return "/memories/" + strconv.FormatInt(id, 10) }

// signedInMember signs a new client in as a new member.
func signedInMember(t *testing.T, a *testkit.App, email string) *testkit.Client {
	t.Helper()
	cl := a.Client(t)
	cl.ActingAs(a.CreateUser(t, email, store.RoleMember))
	return cl
}

func TestMemoryDeletion_DELETEMemoriesMemory_SoftDeletesAMemoryAndItsRelations(t *testing.T) {
	a := testkit.New(t)
	cl := signedInMember(t, a, "member@example.test")
	m := a.CreateMemory(t)
	a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaImage())
	clip := a.CreateClipping(t, m.ID, "https://example.com/a")
	a.CreateMedia(t, store.MediableWebClipping, clip.ID)

	cl.Delete(memoryPath(m.ID), nil).RedirectsTo("/")

	for _, c := range []struct {
		query string
		want  int
	}{
		{`SELECT count(*) FROM memories WHERE deleted_at IS NULL`, 0},
		{`SELECT count(*) FROM memories`, 1},
		{`SELECT count(*) FROM media WHERE deleted_at IS NULL`, 0},
		{`SELECT count(*) FROM web_clippings WHERE deleted_at IS NULL`, 0},
	} {
		if got := countRows(t, a, c.query); got != c.want {
			t.Errorf("%s = %d, want %d", c.query, got, c.want)
		}
	}
}

func TestMemoryDeletion_DELETEMemoriesMemory_RedirectsWithSuccessMessage(t *testing.T) {
	a := testkit.New(t)
	cl := signedInMember(t, a, "member@example.test")
	m := a.CreateMemory(t)

	cl.Delete(memoryPath(m.ID), nil).RedirectsTo("/")

	raw, ok := cl.Session().Get("success")
	var got string
	if !ok || json.Unmarshal(raw, &got) != nil || got != "Memory deleted." {
		t.Errorf("session success = %s (set %v), want \"Memory deleted.\"", raw, ok)
	}
}

func TestMemoryDeletion_DELETEMemoriesMemory_Returns404ForNonExistentMemory(t *testing.T) {
	a := testkit.New(t)
	cl := signedInMember(t, a, "member@example.test")

	cl.Delete("/memories/999", nil).Status(404)
}

func TestMemoryDeletion_DELETEMemoriesMemory_RequiresAuthentication(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)

	a.Client(t).Delete(memoryPath(m.ID), nil).RedirectsTo("/login")
	if got := countRows(t, a, `SELECT count(*) FROM memories WHERE deleted_at IS NULL`); got != 1 {
		t.Errorf("%d live memories after a guest's delete, want 1", got)
	}
}

// A trashed memory is a 404 (the binding), and any member may delete a
// memory another user wrote: PHP has no ownership check.
func TestMemoryDeletion_TrashedIs404AndAnyMemberDeletes(t *testing.T) {
	a := testkit.New(t)
	cl := signedInMember(t, a, "member@example.test")
	trashed := a.CreateMemory(t, testkit.Trashed())
	cl.Delete(memoryPath(trashed.ID), nil).Status(404)

	other := a.CreateUser(t, "other@example.test", store.RoleMember)
	m := a.CreateMemory(t, testkit.Author(other.ID))
	cl.Delete(memoryPath(m.ID), url.Values{}).RedirectsTo("/")
	if !a.Memory(t, m.ID).DeletedAt.Valid {
		t.Error("the other user's memory is still live")
	}
}

// A memory force-deleted between the binding and the handler still
// redirects with the flash: PHP's UPDATE touches no row and does not throw.
func TestMemoryDeletion_ForceDeletedAfterTheBindingRedirects(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	var s *web.Server
	row := web.Route{Method: "DELETE", Pattern: "/race/{memory}", Access: web.Member, Body: web.AnyBody, Bind: []string{"memory"}, Handle: func(w http.ResponseWriter, rq *web.Request) error {
		err := a.Store.Write(rq.R.Context(), func(tx *store.Tx) error {
			_, err := store.ForceDeleteMemory(tx.Context(), tx, rq.Memory.ID)
			return err
		})
		if err != nil {
			return err
		}
		return s.DestroyMemory(w, rq)
	}}
	s = server(t, a, row)
	cl := testkit.NewClient(t, a, s)
	cl.ActingAs(a.CreateUser(t, "member@example.test", store.RoleMember))

	cl.Delete("/race/"+strconv.FormatInt(m.ID, 10), nil).RedirectsTo("/")
	if got := countRows(t, a, `SELECT count(*) FROM memories`); got != 0 {
		t.Errorf("%d memories rows, want 0", got)
	}
	raw, ok := cl.Session().Get("success")
	var got string
	if !ok || json.Unmarshal(raw, &got) != nil || got != "Memory deleted." {
		t.Errorf("session success = %s (set %v), want \"Memory deleted.\"", raw, ok)
	}
}
