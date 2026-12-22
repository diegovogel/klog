package web

import (
	"context"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"os"
	"time"

	"github.com/diegovogel/klog/internal/media"
	"github.com/diegovogel/klog/internal/memories"
	"github.com/diegovogel/klog/internal/validate"
)

// SetSpoolOutput replaces what a file part's bytes are written through, and
// returns the restore.
func SetSpoolOutput(f func(*os.File) io.Writer) func() {
	old := spoolOutput
	spoolOutput = f
	return func() { spoolOutput = old }
}

// NewServerForTest is New with test-only rows appended to the table.
func NewServerForTest(d Deps, rows ...Route) (*Server, error) { return newServer(d, rows) }

// ErrorLevel is the level a failure err of a request with ctx is logged at,
// its answer still taking bytes.
func (s *Server) ErrorLevel(ctx context.Context, err error) slog.Level {
	rq := &Request{R: new(http.Request).WithContext(ctx), st: &reqState{log: &logWriter{}}}
	return s.errorLevel(rq, err)
}

// ActionFailed is actionFailed for a test row whose request has ctx while it
// is logged.
func (s *Server) ActionFailed(ctx context.Context, w http.ResponseWriter, rq *Request, err error) error {
	r := rq.R
	defer func() { rq.R = r }()
	rq.R = r.WithContext(ctx)
	return s.actionFailed(w, rq, "invite", "no", "Changing a role failed", err)
}

// Back is back() for a test row.
func (s *Server) Back(w http.ResponseWriter, rq *Request) error { return s.back(w, rq) }

// Redirect is redirect() for a test row.
func (s *Server) Redirect(w http.ResponseWriter, rq *Request, to string) error {
	return s.redirect(w, rq, to)
}

// DestroyMemory is the memories.destroy handler, for a test row that
// changes the memory between the binding and the handler.
func (s *Server) DestroyMemory(w http.ResponseWriter, rq *Request) error {
	return s.destroyMemory(w, rq)
}

// Render executes a page or a base-set template through the server's views.
func (s *Server) Render(name string, data any) ([]byte, error) { return s.views.Bytes(name, data) }

// PageFor is the Page a handler would build for rq.
func (s *Server) PageFor(rq *Request) Page { return s.page(rq, "") }

// Routes is the server's table.
func (s *Server) Routes() []Route { return s.routes }

// StepNames lists the steps of a row in order.
func (s *Server) StepNames(r *Route) []string {
	var out []string
	for _, st := range s.steps(r) {
		out = append(out, st.name)
	}
	return out
}

// FuncMap is the real template FuncMap.
func (s *Server) FuncMap() template.FuncMap { return s.funcs() }

// Budgets is what is free in the memory and spool budgets.
func (s *Server) Budgets() (memory, spool int64) { return s.memory.available(), s.spool.available() }

// ParseLogin is parseLogin's error for in.
func ParseLogin(in validate.Input) error {
	_, err := parseLogin(in)
	return err
}

// ParseLoginRemember is the remember flag parseLogin reads from in.
func ParseLoginRemember(in validate.Input) (bool, error) {
	f, err := parseLogin(in)
	return f.Remember, err
}

// NewErrorsView wraps an error bag as the views see it.
func NewErrorsView(e validate.Errors) ErrorsView { return ErrorsView{e: e} }

// NewOldView wraps old input as the views see it.
func NewOldView(in validate.Input) OldView { return OldView{in: in} }

// WantsJSON is Laravel's wantsJson().
func WantsJSON(r *http.Request) bool {
	return wantsJSON(acceptableContentTypes(r.Header.Get("Accept")))
}

// SetIdleTimeout shortens how long a multipart body may stall.
func (s *Server) SetIdleTimeout(d time.Duration) { s.idle = d }

// ClientIP is the client IP and HTTPS flag 2.6 derives for r.
func (s *Server) ClientIP(r *http.Request) (netip.Addr, bool) { return s.clientIP(r) }

// StoreLookups are the exists queries ParseStoreMemory runs: a child id
// (trashed children count) and a live tag id, each given the value as
// Laravel binds it.
type StoreLookups struct{ Child, Tag func(raw any) (bool, error) }

// ParseStoreMemory is StoreMemoryRequest over the cleaned input, with the
// upload size cap in bytes and the clock of before_or_equal:today.
func ParseStoreMemory(in validate.Input, l StoreLookups, maxFileSize int64, now time.Time) (memories.CreateInput, error) {
	return parseStoreMemory(prepareStoreMemory(in), storeLookups{child: l.Child, tag: l.Tag}, maxFileSize, now)
}

// SetBeforeBodyParse runs f each time a urlencoded or JSON body starts to
// parse.
func (s *Server) SetBeforeBodyParse(f func()) { s.beforeBodyParse = f }

// BudgetWaiters is how many requests wait on the memory budget.
func (s *Server) BudgetWaiters() int {
	s.memory.mu.Lock()
	defer s.memory.mu.Unlock()
	return len(s.memory.waiters)
}

// PrepareInitUpload is prepareInitUpload.
func PrepareInitUpload(in validate.Input) validate.Input { return prepareInitUpload(in) }

// ParseInitUpload is parseInitUpload.
func ParseInitUpload(in validate.Input, maxFileSize int64) (media.InitInput, error) {
	return parseInitUpload(in, maxFileSize)
}
