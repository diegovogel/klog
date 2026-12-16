package web

import (
	"context"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/diegovogel/klog/internal/sanitize"
	"github.com/diegovogel/klog/internal/validate"
)

// The multipart limits of 2.5: PHP's max_file_uploads as raised for the
// app (D32) and max_multipart_body_parts (max_input_vars + max_file_uploads).
const (
	maxFileParts = 100
	maxParts     = 1100
	textChunk    = 32 << 10
)

// idleTimeout is how long a multipart body may send nothing before the
// request ends, as nginx's client_body_timeout ends a stalled body (2.5).
// Multipart bodies have no overall deadline (uploads), so without it a
// client that stops sending would hold its spool reservation forever.
const idleTimeout = 60 * time.Second

type multipartState struct {
	reader    *multipart.Reader
	builder   *validate.Builder
	query     validate.Input
	body      *idleBody
	limited   io.Reader       // the body behind MaxBytesReader, which drainUnread reads
	pending   *multipart.Part // a file part read up to its headers, not yet handled
	parts     int
	fileParts int
	tokenSeen bool // the head read a _token text part (2.5 step 1)
	lateToken bool // a _token text part came after the csrf step (2.5 step 3)
	done      bool
}

// readMultipartHead is the body step for a multipart body (2.5 step 1):
// within the spool budget, parts are read in order up to the first file
// part after a _token text part, or the end. File parts met before a
// _token are spooled. q is the cleaned query.
func (s *Server) readMultipartHead(rq *Request, q validate.Input) (validate.Input, error) {
	r, st := rq.R, rq.st
	limit := s.d.Config.Uploads.MaxRequestSize
	n := r.ContentLength
	if n < 0 {
		n = limit
	}
	ctx, cancel := context.WithTimeout(r.Context(), readTimeout)
	st.spoolHeld += s.spool.acquire(ctx, n)
	cancel()
	body := &idleBody{ReadCloser: r.Body, rc: http.NewResponseController(st.raw), timeout: s.idle}
	r.Body = http.MaxBytesReader(st.raw, body, limit)
	st.mp = &multipartState{builder: validate.NewBuilder(validate.DefaultLimits), query: q, body: body, limited: r.Body}
	if boundary, ok := phpBoundary(r.Header.Get("Content-Type")); ok {
		st.mp.reader = multipart.NewReader(r.Body, boundary)
	} else {
		// PHP parses no part of a body without a usable boundary, but
		// Laravel still merges the query, and the body is still read to
		// its end against the size limit.
		st.mp.done = true
	}
	if err := s.readParts(rq, true); err != nil {
		return validate.Input{}, err
	}
	return st.mp.input(), nil
}

// phpBoundary finds the boundary of a multipart Content-Type as
// rfc1867.c does, not as RFC 2046 says: the first "boundary" in the header
// (case-sensitive, else case-insensitive, anywhere, a longer parameter name
// included), then everything after the next "=", up to a closing quote
// when it starts with one, else up to the first ',' or ';'. Spaces are
// kept, RFC 2231 is not decoded, and a later duplicate is ignored. No "="
// ("Missing boundary") or no closing quote ("Invalid boundary") means no
// boundary: PHP then parses no part.
func phpBoundary(contentType string) (string, bool) {
	i := strings.Index(contentType, "boundary")
	if i < 0 {
		// zend_str_tolower is ASCII-only and keeps the length, so the index
		// stays valid in contentType; strings.ToLower would not.
		i = strings.Index(sanitize.LowerASCII(contentType), "boundary")
	}
	if i < 0 {
		return "", false
	}
	eq := strings.IndexByte(contentType[i:], '=')
	if eq < 0 {
		return "", false
	}
	b := contentType[i+eq+1:]
	if strings.HasPrefix(b, `"`) {
		end := strings.IndexByte(b[1:], '"')
		if end < 0 {
			return "", false
		}
		return b[1 : 1+end], true
	}
	if end := strings.IndexAny(b, ",;"); end >= 0 {
		b = b[:end]
	}
	return b, true
}

// input is $request->all() for what was read so far: the cleaned fields
// with the query merged under them, then the files (mergeFilesWithInput),
// so file keys follow the query's.
func (mp *multipartState) input() validate.Input {
	fields := mp.textInput()
	return validate.MergeFiles(fields, mp.builder.Files())
}

// textInput is $request->input() without the files: the cleaned text
// fields with the query merged under them. The token is read from it, as
// Laravel's input('_token') never sees a file.
func (mp *multipartState) textInput() validate.Input {
	fields := validate.Clean(mp.builder.Fields())
	return fields.MergeUnder(mp.query)
}

// keysTooLarge is TransformsRequest's limit for a multipart body: the
// query's keys plus those of the text fields read so far.
func (mp *multipartState) keysTooLarge() bool {
	return validate.KeyBytes(mp.query)+validate.KeyBytes(mp.builder.Fields()) > validate.MaxKeyBytes
}

// stepMultipart is 2.5 step 3: after the gates, the rest of the body. A
// _token text part found there is the one PHP would have decided on, so
// the token is checked again.
func (s *Server) stepMultipart(_ http.ResponseWriter, rq *Request) error {
	mp := rq.st.mp
	if mp == nil || mp.done && mp.pending == nil {
		return nil
	}
	if err := s.readParts(rq, false); err != nil {
		return err
	}
	rq.Input = mp.input()
	if mp.lateToken && !s.tokenMatches(rq) {
		s.removeSpool(rq.st)
		return errCSRF
	}
	return nil
}

// readParts reads parts until the end of the body, or, for the head, until
// the first file part after a _token text part, which is kept for later.
func (s *Server) readParts(rq *Request, head bool) error {
	st := rq.st
	mp := st.mp
	for !mp.done || mp.pending != nil {
		p := mp.pending
		mp.pending = nil
		fresh := p == nil
		if fresh {
			if mp.parts >= maxParts {
				mp.done = true
				break
			}
			var err error
			p, err = mp.reader.NextRawPart()
			if err != nil {
				mp.done = true
				if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
					return errTooLarge
				}
				if mp.body.timedOut() {
					return errBodyRead
				}
				// A malformed body keeps what was parsed, as PHP does.
				break
			}
		}
		if len(p.Header.Values("Content-Disposition")) == 0 {
			// rfc1867.c reads a part only when it has a Content-Disposition
			// header; it skips one without and goes on to the next part, and
			// counts only parts with one toward max_multipart_body_parts.
			continue
		}
		if fresh {
			mp.parts++
		}
		name := p.FormName()
		filename, isFile := partFilename(p)
		if name == "" && !isFile {
			// rfc1867.c: a part whose Content-Disposition has neither a name
			// nor a filename is "File Upload Mime headers garbled", and PHP
			// stops parsing there (fileupload_done), keeping what came before.
			mp.done = true
			break
		}
		if name == "" {
			continue
		}
		if isFile {
			if head && mp.tokenSeen {
				mp.pending = p
				break
			}
			if filename == "" || mp.fileParts >= maxFileParts {
				// No file chosen, or past max_file_uploads: the bytes are
				// ignored. A part with no file still takes its place in the
				// array (UPLOAD_ERR_NO_FILE), so a later media[] part gets
				// the next index, as in PHP; Laravel's filterFiles then
				// drops it (Builder.Files).
				if err := discard(p); err != nil {
					return err
				}
				if filename == "" {
					_ = mp.builder.AddFile(name, &validate.UploadedFile{Field: name})
				}
				continue
			}
			mp.fileParts++
			f, err := s.spoolPart(rq, p, name, filename)
			if err != nil {
				return err
			}
			_ = mp.builder.AddFile(name, f)
			st.files = append(st.files, f)
			continue
		}
		value, err := s.readText(rq, p)
		if err != nil {
			return err
		}
		_ = mp.builder.AddField(name, value)
		if name == "_token" {
			if head {
				mp.tokenSeen = true
			} else {
				mp.lateToken = true
			}
		}
	}
	if mp.keysTooLarge() {
		return errKeysTooLarge
	}
	return nil
}

// partFilename reports whether the part is a file part (its
// Content-Disposition has a filename parameter, as PHP's rfc1867 parser
// decides) and the filename.
func partFilename(p *multipart.Part) (string, bool) {
	cd := p.Header.Get("Content-Disposition")
	if _, params, err := mime.ParseMediaType(cd); err == nil {
		name, ok := params["filename"]
		return name, ok
	}
	return p.FileName(), strings.Contains(strings.ToLower(cd), "filename=")
}

// readText reads a text part's value. The bytes kept are added to the
// request's share of the memory budget as they arrive (grow, which never
// waits holding); the read buffer itself is not counted.
func (s *Server) readText(rq *Request, p *multipart.Part) (string, error) {
	var b strings.Builder
	buf := make([]byte, textChunk)
	for {
		n, err := io.ReadFull(p, buf)
		if n > 0 {
			ctx, cancel := context.WithTimeout(rq.R.Context(), readTimeout)
			s.memory.grow(ctx, &rq.st.memHeld, int64(n))
			cancel()
			b.Write(buf[:n])
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return b.String(), nil
		}
		if err != nil {
			return "", partError(err)
		}
	}
}

func discard(p *multipart.Part) error {
	if _, err := io.Copy(io.Discard, p); err != nil {
		return partError(err)
	}
	return nil
}

func partError(err error) error {
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return errTooLarge
	}
	return errBodyRead
}

// drainUnread is 2.5 step 4: before the response, the rest of a body
// without Content-Length (the parts no step read, anything after the
// closing boundary, or a whole body no step reads) is read and discarded
// at the same bound, never kept, so a response that comes before the body
// was read to its end is still the 413 of an oversized body. A body no
// step started gets the multipart read's idle timeout. It reports an
// overflow.
func (s *Server) drainUnread(st *reqState) bool {
	if !st.unread {
		return false
	}
	st.unread = false
	var rest io.Reader
	if st.mp != nil {
		st.mp.done, st.mp.pending = true, nil
		rest = st.mp.limited
	} else {
		body := &idleBody{ReadCloser: st.rq.R.Body, rc: http.NewResponseController(st.raw), timeout: s.idle}
		rest = http.MaxBytesReader(st.raw, body, s.d.Config.Uploads.MaxRequestSize)
	}
	_, err := io.Copy(io.Discard, rest)
	_, over := errors.AsType[*http.MaxBytesError](err)
	return over
}

// idleBody ends a multipart read that waits longer than timeout for the
// client: the timer runs only while a Read is blocked, and when it fires
// it moves the connection's read deadline into the past, which ends that
// Read. Outside a Read no deadline is ever set, so the connection's
// background read after the body is not cut.
type idleBody struct {
	io.ReadCloser
	rc      *http.ResponseController
	timeout time.Duration

	mu    sync.Mutex
	timer *time.Timer
	// arming is what timer's callback acts for. It is replaced only when a
	// Read returns as the timer expires, so the common path allocates
	// nothing (a body is read 32 KiB at a time).
	arming *idleArming
	armed  bool
	fired  bool
}

// idleArming is one timer's callback. A callback that started as its
// Read returned can still be waiting for idleBody.mu when the next Read
// arms; it then finds another arming current and does nothing.
type idleArming struct{ b *idleBody }

func (a *idleArming) fire() { a.b.fire(a) }

func (b *idleBody) Read(p []byte) (int, error) {
	b.arm()
	n, err := b.ReadCloser.Read(p)
	b.disarm()
	if err != nil && b.timedOut() {
		return n, errBodyRead
	}
	return n, err
}

func (b *idleBody) arm() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.armed = true
	if b.timer == nil {
		b.arming = &idleArming{b: b}
		b.timer = time.AfterFunc(b.timeout, b.arming.fire)
		return
	}
	b.timer.Reset(b.timeout)
}

func (b *idleBody) disarm() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.armed = false
	if b.timer != nil && !b.timer.Stop() {
		// The timer expired: its callback has started and may not have run
		// yet. The next arming gets a timer and callback of its own.
		b.timer, b.arming = nil, nil
	}
}

func (b *idleBody) fire(a *idleArming) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.armed || a != b.arming {
		return
	}
	b.fired = true
	_ = b.rc.SetReadDeadline(time.Unix(1, 0))
}

func (b *idleBody) timedOut() bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.fired
}
