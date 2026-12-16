package web

import (
	"fmt"
	"net/http"
	"strings"
)

// Access is who may reach a row (architecture 2.1). The zero value is
// invalid on purpose, so a row that forgets it fails the startup check.
type Access uint8

const (
	Static Access = iota + 1 // no session, no cookies, no CSRF: assets, public files, /up
	Public                   // session started, user optional
	Guest                    // signed-in users are redirected to "/"
	Auth                     // signed in, before two-factor
	Member                   // Auth and two-factor satisfied
	Admin                    // Member and role admin
)

func (a Access) String() string {
	switch a {
	case Static:
		return "Static"
	case Public:
		return "Public"
	case Guest:
		return "Guest"
	case Auth:
		return "Auth"
	case Member:
		return "Member"
	case Admin:
		return "Admin"
	}
	return fmt.Sprintf("Access(%d)", uint8(a))
}

// BodyKind is what a row reads from a body. Every unsafe row accepts a
// urlencoded form, a JSON body and a multipart body (2.4); the
// file kinds also name the file fields the handler reads.
type BodyKind uint8

const (
	NoBody      BodyKind = iota
	AnyBody              // urlencoded, JSON, multipart
	ChunkFiles           // AnyBody, the chunk file of uploads.chunk
	MemoryFiles          // AnyBody, the media[] files of memories.store
)

// Limit names of the named limiters (AppServiceProvider); any other
// non-empty Limit is an unnamed throttle:N,1 written as the decimal N.
const (
	LimitDemoWrites = "demo-writes"
	LimitDemoChunks = "demo-chunks"
)

// Route is one row of the table (2.1). Demo true is block-in-demo. Bind
// names the path wildcards SubstituteBindings resolves: "memory", "user"
// or "uploadSession".
type Route struct {
	Name, Method, Pattern string
	Access                Access
	Limit                 string
	Demo                  bool
	Body                  BodyKind
	Bind                  []string
	PHP                   string
	Handle                HandlerFunc
}

// HandlerFunc answers a matched row after its steps passed.
type HandlerFunc func(w http.ResponseWriter, rq *Request) error

func safeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

// checkRoutes is the startup check of 2.1. It panics, so every test that
// builds a server fails on an invalid table.
func checkRoutes(routes []Route) {
	names := map[string]bool{}
	patterns := map[string]bool{}
	for _, r := range routes {
		id := r.Method + " " + r.Pattern
		switch {
		case r.Access < Static || r.Access > Admin:
			panic(fmt.Sprintf("web: route %s has no valid Access", id))
		case r.Handle == nil:
			panic(fmt.Sprintf("web: route %s has no handler", id))
		case !safeMethod(r.Method) && r.Body == NoBody:
			panic(fmt.Sprintf("web: unsafe route %s has no Body", id))
		case !safeMethod(r.Method) && strings.HasPrefix(r.Pattern, "/settings/") && !r.Demo:
			panic(fmt.Sprintf("web: unsafe settings route %s is not blocked in demo mode", id))
		case r.Access == Static && (r.Body != NoBody || r.Limit != "" || r.Demo || len(r.Bind) > 0):
			panic(fmt.Sprintf("web: static route %s has steps it cannot run", id))
		case patterns[id]:
			panic(fmt.Sprintf("web: route %s is registered twice", id))
		}
		patterns[id] = true
		if r.Name != "" {
			if names[r.Name] {
				panic(fmt.Sprintf("web: route name %q is used twice", r.Name))
			}
			names[r.Name] = true
		}
		for _, b := range r.Bind {
			if _, ok := bindings[b]; !ok {
				panic(fmt.Sprintf("web: route %s binds unknown %q", id, b))
			}
			if !strings.Contains(r.Pattern, "{"+b+"}") {
				panic(fmt.Sprintf("web: route %s binds %q, which its pattern lacks", id, b))
			}
		}
	}
}
