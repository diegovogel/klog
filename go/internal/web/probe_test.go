package web_test

import (
	"testing"

	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// TestProbe_StandsInForHome: /probe answers a signed-in member like GET /
// would get through the Member pipeline, and sends a guest to /login.
func TestProbe_StandsInForHome(t *testing.T) {
	a := testkit.New(t)
	probeClient(t, a).Get("/probe").RedirectsTo("/login")
	cl := probeClient(t, a)
	cl.ActingAs(a.CreateUser(t, "member@example.test", store.RoleMember))
	cl.Get("/probe").Status(200).Contains("probe ok")
}
