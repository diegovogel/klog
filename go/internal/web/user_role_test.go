package web_test

import (
	"io"
	"net/http"
	"testing"

	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
	"github.com/diegovogel/klog/internal/web"
)

// loginAdminRow is a test-only Admin row: the manage-app-settings gate is
// the Admin access level (RequireAdmin), which every admin settings route
// goes through.
func loginAdminRow() web.Route {
	return web.Route{Method: http.MethodGet, Pattern: "/admin-probe", Access: web.Admin, Handle: func(w http.ResponseWriter, _ *web.Request) error {
		w.WriteHeader(http.StatusOK)
		_, err := io.WriteString(w, "admin ok")
		return err
	}}
}

func TestUserRole_ManageAppSettingsGate_AllowsAdmins(t *testing.T) {
	a := testkit.New(t)
	cl := client(t, a, loginAdminRow())
	cl.ActingAs(a.CreateUser(t, "admin@example.test", store.RoleAdmin))
	cl.Get("/admin-probe").Status(200).Contains("admin ok")
}

func TestUserRole_ManageAppSettingsGate_DeniesMembers(t *testing.T) {
	a := testkit.New(t)
	cl := client(t, a, loginAdminRow())
	cl.ActingAs(a.CreateUser(t, "member@example.test", store.RoleMember))
	cl.Get("/admin-probe").Status(403)
}
