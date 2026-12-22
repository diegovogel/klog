package web

import (
	"context"
	"net/http"
	"net/netip"
	"time"

	"github.com/diegovogel/klog/internal/session"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/validate"
)

// Request is what a step and a handler get (2.3). Session is nil on Static
// rows; User is nil for guests. Input is the cleaned input: the query
// string on GET, the body with the query string merged under it otherwise
// (2.4).
type Request struct {
	R        *http.Request
	Route    *Route
	Session  *session.Session
	User     *store.User
	Input    validate.Input
	ClientIP netip.Addr
	HTTPS    bool
	Now      time.Time

	Memory *store.Memory        // bound {memory}
	Target *store.User          // bound {user}
	Upload *store.UploadSession // bound {uploadSession}

	st *reqState
}

// PathValue is the decoded value of a path wildcard.
func (rq *Request) PathValue(name string) string { return rq.R.PathValue(name) }

// JSON is Laravel's expectsJson() for this request.
func (rq *Request) JSON() bool { return ExpectsJSON(rq.R) }

// reqState is what the global steps learn about a request and what must
// be undone when it ends.
type reqState struct {
	raw       http.ResponseWriter // the server's writer (MaxBytesReader, ResponseController)
	log       *logWriter          // what was answered, and a failed write
	rawPath   string              // the escaped path before the trailing-slash trim
	publicHit bool                // an existing public file: no maintenance, no security headers
	rq        *Request

	form      *validate.Input // the cleaned urlencoded or JSON body readEarly read, on any method
	memHeld   int64           // bytes taken from the memory budget
	spoolDir  string          // tmp/ folder of this request's spooled parts, "" if none
	spoolHeld int64           // bytes taken from the spool budget
	mp        *multipartState
	files     []*validate.UploadedFile

	// unread is a body without Content-Length that has not been read to
	// its end: it is drained before the response (2.5 step 4).
	unread bool
	// noSession: a global 413 answered, which in PHP comes before
	// StartSession, so the session is not saved.
	noSession bool
	// rememberTried: the remember cookie was looked at, which Laravel does
	// at most once a request (SessionGuard::$recallAttempted).
	rememberTried bool
	// signedOut is the id of the user a logout or kick signed out (0:
	// none), for the request log (section 10).
	signedOut int64
	// generation is the demo reset gate's as the request arrived, and leave
	// lets a reset go on once the row is done.
	generation uint64
	leave      func()
}

// signOut drops the request's user after its session was invalidated
// (logout, kick). The request log still names that user.
func (rq *Request) signOut() {
	if rq.User != nil {
		rq.st.signedOut = rq.User.ID
	}
	rq.User = nil
}

type stateKey struct{}

func stateOf(r *http.Request) *reqState {
	st, _ := r.Context().Value(stateKey{}).(*reqState)
	return st
}

func withState(r *http.Request, st *reqState) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), stateKey{}, st))
}
