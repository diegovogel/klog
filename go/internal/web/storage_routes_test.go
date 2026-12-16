package web_test

import (
	"net/http"
	"testing"

	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

func TestStorageRoutes_LocalDiskServeRoutes_DoesNotRegisterTheFrameworkStorageRoutes(t *testing.T) {
	a := testkit.New(t)
	for _, r := range server(t, a).Routes() {
		if r.Name == "storage.local" || r.Name == "storage.local.upload" {
			t.Errorf("route %s is registered", r.Name)
		}
	}
}

func TestStorageRoutes_LocalDiskServeRoutes_AnswersGETStorageXLikeAnyOtherUnknownPath(t *testing.T) {
	for name, signedIn := range map[string]bool{"for a guest": false, "for a signed-in user": true} {
		t.Run(name, func(t *testing.T) {
			a := testkit.New(t)
			cl := a.Client(t)
			if signedIn {
				cl.ActingAs(a.CreateUser(t, "ana@example.test", store.RoleMember))
			}
			unknown := cl.Get("/no-such-page")
			storage := cl.Get("/storage/x")
			if storage.Code != unknown.Code || storage.Header.Get("Content-Type") != unknown.Header.Get("Content-Type") {
				t.Errorf("/storage/x: %d %q; unknown path: %d %q", storage.Code, storage.Header.Get("Content-Type"), unknown.Code, unknown.Header.Get("Content-Type"))
			}
			if storage.Text() != unknown.Text() {
				t.Errorf("bodies differ:\n%s\n---\n%s", storage.Text(), unknown.Text())
			}
		})
	}
}

func TestStorageRoutes_LocalDiskServeRoutes_AnswersPOSTPUTAndOPTIONSOnStorageXLikeAnyOtherUnknownPath(t *testing.T) {
	for name, method := range map[string]string{"('POST')": http.MethodPost, "('PUT')": http.MethodPut, "('OPTIONS')": http.MethodOptions} {
		t.Run(name, func(t *testing.T) {
			cl := testkit.New(t).Client(t)
			unknown := cl.Do(cl.Request(method, "/no-such-page", nil))
			storage := cl.Do(cl.Request(method, "/storage/x", nil))
			if storage.Code != unknown.Code || storage.Header.Get("Allow") != unknown.Header.Get("Allow") {
				t.Errorf("/storage/x: %d %q; unknown path: %d %q", storage.Code, storage.Header.Get("Allow"), unknown.Code, unknown.Header.Get("Allow"))
			}
		})
	}
}
