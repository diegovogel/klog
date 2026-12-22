package app_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/app"
	"github.com/diegovogel/klog/internal/cron"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// phpCommands names the Go task for each command of routes/console.php.
var phpCommands = map[string]string{
	"clippings:fetch-content": "clippings fetch-content",
	"clippings:screenshot":    "clippings screenshot",
}

// closures are routes/console.php's unnamed tasks, in its order.
var closures = []string{"uploads cleanup", "devices prune", "invites purge"}

// TestScheduler_SameTasksAsPHP: the tasks, their order and their times are
// those PHP registers in each mode, plus the housekeeping. The demo reset is
// not built yet.
func TestScheduler_SameTasksAsPHP(t *testing.T) {
	b, err := os.ReadFile("../../testdata/golden/cron.json")
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		Data struct {
			Schedule map[string][]struct{ Expr, Command string }
		}
	}
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	for mode, opts := range map[string][]testkit.Option{"normal": nil, "demo": {testkit.WithDemo()}} {
		events := g.Data.Schedule[mode]
		if len(events) == 0 {
			t.Fatalf("%s: the golden has no schedule", mode)
		}
		var want []string
		unnamed := 0
		for _, e := range events {
			if e.Command == "demo:reset" {
				continue
			}
			name := phpCommands[e.Command]
			if e.Command == "" && unnamed < len(closures) {
				name, unnamed = closures[unnamed], unnamed+1
			}
			s, err := cron.Parse(e.Expr)
			if err != nil || name == "" {
				t.Fatalf("%s: event %+v: %v", mode, e, err)
			}
			want = append(want, taskString(name, s))
		}
		housekeeping, err := cron.Parse("30 4 * * *")
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, taskString("housekeeping", housekeeping))

		scheduler, err := testkit.New(t, opts...).Scheduler()
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, task := range scheduler.Tasks {
			got = append(got, taskString(task.Name, task.Schedule))
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: tasks\n%q, want\n%q", mode, got, want)
		}
	}
}

func taskString(name string, s cron.Schedule) string {
	b, err := json.Marshal(struct {
		Name string
		Days string
	}{name, due(s)})
	if err != nil {
		panic(err)
	}
	return string(b)
}

// due is the minutes of one week that s names.
func due(s cron.Schedule) string {
	var out []string
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for at := start; at.Before(start.AddDate(0, 0, 7)); at = at.Add(time.Minute) {
		if s.Match(at) {
			out = append(out, at.Format("02 15:04"))
		}
	}
	return strings.Join(out, ",")
}

// tickAt is the first time of day hh:mm after the testkit clock's start.
func tickAt(hour, minute int) time.Time {
	return time.Date(testkit.Start.Year(), testkit.Start.Month(), testkit.Start.Day()+1, hour, minute, 0, 0, time.UTC)
}

// TestScheduler_TakesAScreenshotAt2OnlyWhenDue is the schedule's condition
// through the scheduler.
func TestScheduler_TakesAScreenshotAt2OnlyWhenDue(t *testing.T) {
	for _, installed := range []bool{true, false} {
		browser := testkit.NewBrowser()
		internet := testkit.NewInternet(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, "<p>A page</p>")
		}))
		internet.Set("example.com", "93.184.216.34")
		a := testkit.New(t, testkit.WithBrowser(browser), testkit.WithInternet(internet))
		a.CreateClipping(t, a.CreateMemory(t).ID, "http://example.com/")
		if installed {
			start(t, a)
			a.DrainJobs(t)
		}
		a.Tick(t, tickAt(2, 0))
		pages := 0
		for _, shot := range browser.Shots() {
			if shot.URL == "http://example.com/" {
				pages++
			}
		}
		if (pages == 1) != installed {
			t.Errorf("installed %v: %d captures of the page", installed, pages)
		}
	}
}

// TestScheduler_FetchesContentAt1ExceptInDemo: the public demo fetches no
// visitor's address.
func TestScheduler_FetchesContentAt1ExceptInDemo(t *testing.T) {
	for _, demo := range []bool{false, true} {
		internet := testkit.NewInternet(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, "<html><body><p>Fetched text</p></body></html>")
		}))
		internet.Set("example.com", "93.184.216.34")
		opts := []testkit.Option{testkit.WithInternet(internet)}
		if demo {
			opts = append(opts, testkit.WithDemo())
		}
		a := testkit.New(t, opts...)
		a.CreateClipping(t, a.CreateMemory(t).ID, "http://example.com/")
		a.Tick(t, tickAt(1, 0))
		if n := len(internet.Requests()); (n > 0) == demo {
			t.Errorf("demo %v: %d requests", demo, n)
		}
		var content int
		if err := a.Store.Read().QueryRowContext(context.Background(),
			`SELECT count(*) FROM web_clippings WHERE content LIKE '%Fetched text%'`).Scan(&content); err != nil {
			t.Fatal(err)
		}
		if (content == 1) == demo {
			t.Errorf("demo %v: %d clippings with content", demo, content)
		}
	}
}

func count(t *testing.T, a *testkit.App, table string) (n int) {
	t.Helper()
	if err := a.Store.Read().QueryRowContext(context.Background(), `SELECT count(*) FROM `+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestScheduler_CleansUpEachNight: each nightly task removes what has
// expired, at its own time.
func TestScheduler_CleansUpEachNight(t *testing.T) {
	a := testkit.New(t)
	now := a.Clock().Now()
	old := now.Add(-100 * 24 * time.Hour)
	user := a.CreateUser(t, "member@example.com", store.RoleMember,
		testkit.RememberedDevice("device-token-device-token", old))
	a.CreateUploadSession(t, testkit.UploadOpts{UserID: user.ID, CreatedAt: old})
	stub := a.CreateUser(t, "invited@example.com", store.RoleMember, testkit.NoRememberToken())
	a.CreateInvite(t, stub.ID, testkit.InviteExpired())

	left := func() []int {
		return []int{count(t, a, "upload_sessions"), count(t, a, "two_factor_remembered_devices"), count(t, a, "user_invites")}
	}
	for _, step := range []struct {
		at   time.Time
		want []int
	}{
		{tickAt(2, 59), []int{1, 1, 1}},
		{tickAt(3, 0), []int{0, 1, 1}},
		{tickAt(3, 30), []int{0, 0, 1}},
		{tickAt(4, 0), []int{0, 0, 0}},
	} {
		a.Tick(t, step.at)
		if got := left(); !slices.Equal(got, step.want) {
			t.Errorf("after %s: sessions, devices, invites %v, want %v", step.at.Format("15:04"), got, step.want)
		}
	}
}

// TestScheduler_HousekeepingKeepsWhatIsStillGood: a session on its last
// second, an unexpired value and a week-old or unfinished job stay.
func TestScheduler_HousekeepingKeepsWhatIsStillGood(t *testing.T) {
	a := testkit.New(t)
	now := tickAt(4, 30)
	lifetime := a.Config.SessionLifetime
	week := 7 * 24 * time.Hour
	write(t, a, func(ctx context.Context, tx *store.Tx) error {
		for i, seen := range []time.Time{now.Add(-lifetime - time.Second), now.Add(-lifetime), now} {
			if err := store.InsertSession(ctx, tx, store.SessionRow{IDHash: []byte{byte(i)}, CSRFToken: "t", Data: "{}",
				CreatedAt: seen.Unix(), LastSeenAt: seen.Unix()}); err != nil {
				return err
			}
		}
		for key, expires := range map[string]time.Time{"gone": now.Add(-time.Second), "kept": now.Add(time.Minute)} {
			if err := store.PutKV(ctx, tx, key, "v", expires); err != nil {
				return err
			}
		}
		// Finished just over a week ago, a week ago, and never.
		for _, at := range []time.Time{now.Add(-week - time.Second), now.Add(-week)} {
			if err := store.EnqueueJob(ctx, tx, "probe", "{}", 1, at); err != nil {
				return err
			}
			j, ok, err := store.ClaimJob(ctx, tx, at)
			if err != nil || !ok {
				return err
			}
			if _, err := store.FinishJob(ctx, tx, j.ID, at); err != nil {
				return err
			}
		}
		return store.EnqueueJob(ctx, tx, "probe", "{}", 1, now.Add(-2*week))
	})
	a.Tick(t, now)
	for table, want := range map[string]int{"sessions": 2, "kv": 1, "jobs": 2} {
		if n := count(t, a, table); n != want {
			t.Errorf("%s: %d rows, want %d", table, n, want)
		}
	}
	if logs := a.Logs(); strings.Contains(logs, `"level":"ERROR"`) {
		t.Errorf("logs:\n%s", logs)
	}
}

// TestScheduler_DoesNothingInMaintenance: no task runs and no job is taken,
// as `schedule:run` and `queue:work` do nothing while the app is down.
func TestScheduler_DoesNothingInMaintenance(t *testing.T) {
	browser := testkit.NewBrowser()
	a := testkit.New(t, testkit.WithBrowser(browser))
	user := a.CreateUser(t, "member@example.com", store.RoleMember)
	a.CreateUploadSession(t, testkit.UploadOpts{UserID: user.ID, CreatedAt: a.Clock().Now().Add(-100 * 24 * time.Hour)})
	a.CreateClipping(t, a.CreateMemory(t).ID, "http://example.com/")
	start(t, a)
	if err := app.SetMaintenance(a.Data, true); err != nil {
		t.Fatal(err)
	}
	if !a.InMaintenance() {
		t.Fatal("not in maintenance")
	}
	a.Tick(t, tickAt(3, 0))
	if n := count(t, a, "upload_sessions"); n != 1 {
		t.Errorf("%d upload sessions after 03:00", n)
	}
	if n := a.DrainJobs(t); n != 0 {
		t.Errorf("%d jobs ran", n)
	}
	// Turned off twice: the second one finds nothing to remove.
	for range 2 {
		if err := app.SetMaintenance(a.Data, false); err != nil {
			t.Fatal(err)
		}
	}
	if a.InMaintenance() {
		t.Fatal("still in maintenance")
	}
	a.Tick(t, tickAt(3, 0))
	if n := count(t, a, "upload_sessions"); n != 0 {
		t.Errorf("%d upload sessions after maintenance", n)
	}
	if n := a.DrainJobs(t); n != 1 {
		t.Errorf("%d jobs ran", n)
	}
}
