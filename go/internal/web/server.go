// Package web is the HTTP layer (architecture 2): the route table, the
// pipeline that runs Laravel's middleware for each row, the response
// helpers and the handlers.
package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/clippings"
	"github.com/diegovogel/klog/internal/config"
	"github.com/diegovogel/klog/internal/demo"
	"github.com/diegovogel/klog/internal/media"
	"github.com/diegovogel/klog/internal/netguard"
	"github.com/diegovogel/klog/internal/session"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/web/static"
)

// Deps is what the server needs, built by cli serve (and testkit) from an
// *app.App and the embedded trees. It stands in for 9.1's
// web.New(a *app.App), which would take those fields from the App itself.
type Deps struct {
	Config    *config.Config
	DB        *store.DB
	Now       func() time.Time
	Rand      io.Reader
	Logger    *slog.Logger
	Data      *os.Root // KLOG_DATA_DIR: the "maintenance" marker; spool files under SpoolDir
	Sessions  *session.Store
	Demo      demo.Policy
	Gate      *demo.Gate
	Templates fs.FS // templates.FS
	Assets    fs.FS // assets.FS (css/, js/)
	Public    fs.FS // public.FS
	ModTime   time.Time
	// Auth is the auth service (login, remember, two-factor, invites); it
	// holds the app's mail sender.
	Auth *auth.Service
	// SpoolDir is the folder in Data where requests spool file parts, one
	// folder per request: the process's tmp/<pid>/http (architecture 9.2).
	// It must be inside tmp/.
	SpoolDir string
	// Media is Data's media/ folder as its own root, for media serving.
	Media *os.Root
	// Removals removes files under Data's media/ and chunks/ (architecture
	// 4.6).
	Removals *media.Removals
	// Uploads serves the uploads routes (architecture 9.3).
	Uploads *media.Uploads
	// JobsWake, when set, is called after a commit that may have queued
	// jobs (a memory with media, a Chromium check), so the worker starts
	// them without waiting for its next poll.
	JobsWake func()
	// Net sends the URL check's requests.
	Net *netguard.Client
	// Shots is the screenshot feature, whose status the settings page polls.
	Shots *clippings.Feature
}

// Server is the app's http.Handler.
type Server struct {
	d        Deps
	routes   []Route
	byName   map[string]*Route
	mux      *http.ServeMux
	views    *Views
	manifest *static.Manifest
	cop      *http.CrossOriginProtection
	memory   *budget
	spool    *budget
	idle     time.Duration // idleTimeout; shorter in tests
	inflight sync.WaitGroup
	// stopping ends, through stop, when the server has stopped waiting
	// politely for its requests (Shutdown).
	stopping context.Context
	stop     context.CancelFunc
	// beforeBodyParse, when set, runs as a urlencoded or JSON body starts
	// to parse (tests).
	beforeBodyParse func()
}

// wakeJobs tells the worker that a job may be waiting.
func (s *Server) wakeJobs() {
	if s.d.JobsWake != nil {
		s.d.JobsWake()
	}
}

// outliveClient is the context of work a browser that goes away must not
// stop half way. It still ends when the server stops, so a hung send fails,
// and is undone, before the process exits.
func (s *Server) outliveClient(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	unhook := context.AfterFunc(s.stopping, cancel)
	return ctx, func() { unhook(); cancel() }
}

// New builds the server: the asset manifest, the route table (which
// panics when invalid, 2.1) and the parsed templates.
func New(d Deps) (*Server, error) { return newServer(d, nil) }

// newServer is New with extra rows appended to the table, for tests.
func newServer(d Deps, extra []Route) (*Server, error) {
	if err := d.check(); err != nil {
		return nil, err
	}
	m, err := static.NewManifest(d.Assets)
	if err != nil {
		return nil, err
	}
	s := &Server{d: d, manifest: m, idle: idleTimeout}
	s.stopping, s.stop = context.WithCancel(context.Background())
	s.routes = append(s.table(), extra...)
	checkRoutes(s.routes)
	s.byName = map[string]*Route{}
	for i := range s.routes {
		if n := s.routes[i].Name; n != "" {
			s.byName[n] = &s.routes[i]
		}
	}
	s.mux = s.buildMux()
	if s.views, err = NewViews(d.Templates, s.funcs()); err != nil {
		return nil, err
	}
	if s.cop, err = newCrossOrigin(d.Config); err != nil {
		return nil, err
	}
	up := d.Config.Uploads
	s.memory = newBudget(max(up.BodyMemoryBudget, up.MaxRequestSize))
	s.spool = newBudget(max(up.SpoolDiskBudget, up.MaxRequestSize))
	return s, nil
}

func (d *Deps) check() error {
	var missing []string
	for name, nilValue := range map[string]bool{
		"Config": d.Config == nil, "DB": d.DB == nil, "Now": d.Now == nil, "Rand": d.Rand == nil,
		"Logger": d.Logger == nil, "Data": d.Data == nil, "Sessions": d.Sessions == nil,
		"Templates": d.Templates == nil, "Assets": d.Assets == nil, "Public": d.Public == nil,
		"Auth": d.Auth == nil, "Media": d.Media == nil, "Removals": d.Removals == nil,
		"Uploads": d.Uploads == nil, "Net": d.Net == nil, "Shots": d.Shots == nil,
	} {
		if nilValue {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("web: Deps lacks %s", strings.Join(missing, ", "))
	}
	if rest, ok := strings.CutPrefix(d.SpoolDir, "tmp/"); !ok || rest == "" || path.Clean(d.SpoolDir) != d.SpoolDir {
		return fmt.Errorf("web: Deps.SpoolDir %q is not a folder inside tmp/", d.SpoolDir)
	}
	return nil
}

// Assets is the server's one asset manifest (AssetManifest's singleton).
func (s *Server) Assets() *static.Manifest { return s.manifest }

// HTTPServer is the net/http server for addr with the limits of 2.5: no
// global read or write timeout (uploads and media streaming), a 10 s
// header timeout, 120 s idle connections and 64 KiB of headers.
func (s *Server) HTTPServer(addr string) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           s,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          slog.NewLogLogger(s.d.Logger.Handler(), slog.LevelWarn),
	}
}

// Shutdown waits until every request ServeHTTP started has returned, or
// ctx ends (8.3). The caller stops accepting connections and gives running
// requests their grace first, so what still runs on a context of
// outliveClient is stopped now.
func (s *Server) Shutdown(ctx context.Context) error {
	s.stop()
	done := make(chan struct{})
	go func() {
		s.inflight.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return errors.Join(errors.New("web: requests still running at shutdown"), ctx.Err())
	}
}
