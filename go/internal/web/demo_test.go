package web_test

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/demo"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
	"github.com/diegovogel/klog/internal/web"
)

// demoAdmin is a demo app with a signed-in administrator.
func demoAdmin(t *testing.T) (*testkit.App, *testkit.Client, store.User) {
	t.Helper()
	a := testkit.New(t, testkit.WithDemo())
	u, cl := adminClient(t, a)
	return a, cl, u
}

func installBlocked(t *testing.T, a *testkit.App, cl *testkit.Client, res *testkit.Response) {
	t.Helper()
	res.RedirectsTo(settingsPage)
	if got := flashed(t, cl, "error"); got != demo.BlockedMessage {
		t.Errorf("flash error %q", got)
	}
	if n := len(checkJobs(t, a)); n != 0 {
		t.Errorf("%d jobs", n)
	}
}

func TestDemoMode_BlockInDemoGuardrail_BlocksDestructiveAdminActionsInDemoMode(t *testing.T) {
	a, cl, _ := demoAdmin(t)
	installBlocked(t, a, cl, cl.Post(installPath, nil, "Referer", "http://localhost/settings"))
}

func TestDemoMode_BlockInDemoGuardrail_IsANoOpOutsideDemoMode(t *testing.T) {
	a := testkit.New(t)
	_, cl := adminClient(t, a)
	cl.Post(installPath, nil).RedirectsTo(settingsPage)
	if n := len(checkJobs(t, a)); n != 1 {
		t.Errorf("%d jobs", n)
	}
}

func TestDemoMode_BlockInDemoGuardrail_DoesNotChangeTheSharedPasswordInDemoModeLockOutVector(t *testing.T) {
	a, cl, u := demoAdmin(t)
	cl.Patch(passwordPath, passwordForm("password", "hijacked-password"), "Referer", "http://localhost/settings").
		RedirectsTo(settingsPage)
	if a.User(t, u.ID).Password != u.Password {
		t.Error("the password changed")
	}
}

func TestDemoMode_BlockInDemoGuardrail_DoesNotAutoInstallScreenshotPackagesViaTheToggleInDemoMode(t *testing.T) {
	a, cl, _ := demoAdmin(t)
	installBlocked(t, a, cl, cl.Patch(screenshotsPath, url.Values{"enabled": {"1"}}, "Referer", "http://localhost/settings"))
}

func TestDemoMode_DemoAbuseThrottling_ThrottlesEveryUploadMemoryWriteRouteWithTheDemoLimiters(t *testing.T) {
	a := testkit.New(t, testkit.WithDemo())
	want := map[string]string{
		"uploads.chunk": web.LimitDemoChunks, "uploads.init": web.LimitDemoWrites, "uploads.cancel": web.LimitDemoWrites,
		"memories.store": web.LimitDemoWrites, "memories.destroy": web.LimitDemoWrites,
	}
	for _, r := range server(t, a).Routes() {
		if limit, ok := want[r.Name]; ok {
			if r.Limit != limit {
				t.Errorf("%s: limit %q, want %q", r.Name, r.Limit, limit)
			}
			delete(want, r.Name)
		}
	}
	if len(want) != 0 {
		t.Errorf("no such rows: %v", want)
	}
}

// onFirstRead runs do as the body is first read, which is after the request
// arrived and before its handler.
type onFirstRead struct {
	r  io.Reader
	do func()
}

func (o *onFirstRead) Read(p []byte) (int, error) {
	if o.do != nil {
		o.do()
		o.do = nil
	}
	return o.r.Read(p)
}

// D135: a write that a demo reset overtook answers as the maintenance page
// does and changes nothing.
func TestResetGate_RefusesAWriteThatAResetOvertook(t *testing.T) {
	a := testkit.New(t, testkit.WithDemo())
	cl := a.Client(t)
	cl.ActingAs(a.CreateUser(t, "m@example.test", store.RoleMember))
	cl.Get("/offline")
	post := func(body io.Reader) *testkit.Response {
		r := cl.Request(http.MethodPost, "/memories", body)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return cl.Do(r)
	}
	form := func() io.Reader {
		return strings.NewReader(url.Values{"_token": {cl.Token()}, "memory_date": {"2026-01-01"}}.Encode())
	}
	refused := func(res *testkit.Response) {
		t.Helper()
		res.Status(503)
		if res.Header.Get("Retry-After") != "5" || len(res.Header.Values("Set-Cookie")) != 0 {
			t.Errorf("headers %v", res.Header)
		}
		if n := memoryCount(t, a); n != 0 {
			t.Errorf("%d memories", n)
		}
	}

	if err := a.Gate.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	refused(post(form()))
	// A read is not held.
	cl.Get("/memories/create").Status(200)
	a.Gate.Open()

	// The reset runs whole while the body arrives.
	refused(post(&onFirstRead{r: form(), do: func() {
		if err := a.Gate.Close(context.Background()); err != nil {
			t.Error(err)
		}
		a.Gate.Open()
	}}))

	post(form()).RedirectsTo("/")
	if n := memoryCount(t, a); n != 1 {
		t.Errorf("%d memories", n)
	}
	// The row left the gate, so a reset does not wait for it.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := a.Gate.Close(ctx); err != nil {
		t.Errorf("Close: %v", err)
	}
}
