package clippings

// Screenshots of web clippings: ScreenshotService, ScreenshotClippings and
// MediaStorageService::storeScreenshotForClipping.

import (
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/diegovogel/klog/internal/config"
	"github.com/diegovogel/klog/internal/media"
	"github.com/diegovogel/klog/internal/netguard"
	"github.com/diegovogel/klog/internal/proc"
	"github.com/diegovogel/klog/internal/sanitize"
	"github.com/diegovogel/klog/internal/secret"
	"github.com/diegovogel/klog/internal/store"
)

// Screenshotter captures the screenshots of web clippings.
type Screenshotter struct {
	DB      *store.DB
	Data    *os.Root // the data folder
	DataDir string   // and its path, which the browser is given
	// WorkDir is the folder under tmp/ (data-root-relative) that holds a
	// folder for each capture.
	WorkDir  string
	Browser  Browser
	Net      *netguard.Client
	Removals *media.Removals
	Now      func() time.Time
	Rand     io.Reader
	Log      *slog.Logger
}

// NonPublicError is a clipping the browser is not let open, or a page that
// led where the proxy refused to go (NonPublicUrlException). It is a
// netguard.ErrNotPublic.
type NonPublicError struct {
	Hosts []string // what the proxy refused; none when the URL itself was
	err   error    // the URL check's refusal
}

func (e *NonPublicError) Error() string {
	if len(e.Hosts) == 0 {
		return e.err.Error()
	}
	return "The page reached a non-public address: " + strings.Join(e.Hosts, ", ")
}

func (e *NonPublicError) Is(target error) bool { return target == netguard.ErrNotPublic }

// refused is the NonPublicError over the refusals match takes, each host
// once, or nil when it takes none.
func refused(refusals []refusal, match func(refusal) bool) error {
	var hosts []string
	for _, r := range refusals {
		if match(r) && !slices.Contains(hosts, r.Host) {
			hosts = append(hosts, r.Host)
		}
	}
	if hosts == nil {
		return nil
	}
	return &NonPublicError{Hosts: hosts}
}

// browserURL is what the browser is given for a clipping's stored URL. The
// screenshot library refuses non-ASCII characters, which the memory form
// accepts, so those bytes are percent-encoded (register D85); then it trims
// and applies filter_var, and refuses the schemes that read local files.
func browserURL(stored string) (string, error) {
	var b strings.Builder
	for i := range len(stored) {
		if c := stored[i]; c >= 0x80 {
			fmt.Fprintf(&b, "%%%02X", c)
		} else {
			b.WriteByte(c)
		}
	}
	url := sanitize.Trim(b.String())
	if !netguard.ValidURL(url) {
		return "", fmt.Errorf("The given URL `%s` is not a valid URL", url)
	}
	// Only ASCII is left, so ToLower is PHP's strtolower.
	if lower := strings.ToLower(url); strings.HasPrefix(lower, "file:") || strings.HasPrefix(lower, "view-source") {
		return "", errors.New("An URL is not allow to start with file:// or file:/")
	}
	return url, nil
}

// Capture takes url's screenshot into a file of a folder of its own. file is
// relative to the data folder; done removes it and the folder. With
// refuseErrorPage, a page that answers 400 to 599 fails (the proxy answers
// 502 for a plain-http site that is down).
//
// The error is a NonPublicError when the URL is not http or https on a public
// host, or the page reached an address that isn't.
func (s *Screenshotter) Capture(ctx context.Context, url string, refuseErrorPage bool) (file string, done func(), err error) {
	if err := s.Net.CheckURL(ctx, url); err != nil {
		if errors.Is(err, netguard.ErrNotPublic) {
			return "", nil, &NonPublicError{err: err}
		}
		return "", nil, err
	}
	target, err := browserURL(url)
	if err != nil {
		return "", nil, err
	}

	folder, err := s.newFolder()
	if err != nil {
		return "", nil, err
	}
	defer func() {
		if err != nil {
			folder.remove()
		}
	}()

	file = folder.picture
	refusals, err := s.shoot(ctx, Shot{URL: target, Dir: folder.browser, RefuseErrorPage: refuseErrorPage}, file)
	// A picture over the limit was still taken: PHP's browser saves it, so
	// only a refused page or frame makes that clipping a skip.
	if err != nil && !errors.Is(err, ErrTooLarge) {
		// A navigation the proxy refused can fail the capture outright.
		if np := refused(refusals, func(refusal) bool { return true }); np != nil {
			return "", nil, np
		}
		return "", nil, err
	}
	// The page went somewhere the proxy refused, so the screenshot shows the
	// refusal, not the page. A refused image or script leaves the page as it
	// is, only missing that piece.
	if np := refused(refusals, func(r refusal) bool { return r.Document }); np != nil {
		return "", nil, np
	}
	if err != nil {
		return "", nil, err
	}
	info, err := s.Data.Stat(file)
	if err != nil {
		return "", nil, fmt.Errorf("reading the screenshot: %w", err)
	}
	if info.Size() > MaxScreenshotBytes {
		return "", nil, &oversizeError{info.Size(), MaxScreenshotBytes}
	}
	return file, folder.remove, nil
}

// captureFolder is the work folder of one capture.
type captureFolder struct {
	browser string // the browser's own folder, as an absolute path
	picture string // the screenshot's file, relative to the data folder
	remove  func() // removes the folder, the picture with it
}

func (s *Screenshotter) newFolder() (captureFolder, error) {
	id, err := secret.Bytes(s.Rand, 8)
	if err != nil {
		return captureFolder{}, err
	}
	folder := path.Join(s.WorkDir, hex.EncodeToString(id))
	if err := s.Data.MkdirAll(folder+"/browser", 0o700); err != nil {
		return captureFolder{}, fmt.Errorf("making the capture folder: %w", err)
	}
	return captureFolder{
		browser: filepath.Join(s.DataDir, folder, "browser"),
		picture: folder + "/screenshot.png",
		remove:  func() { s.removeFolder(folder) },
	}, nil
}

// shoot runs the browser for one shot behind a capture proxy of its own and
// writes the picture to file. The refusals are returned however it ends.
func (s *Screenshotter) shoot(ctx context.Context, shot Shot, file string) (_ []refusal, err error) {
	proxy, err := startProxy(s.Net)
	if err != nil {
		return nil, err
	}
	defer proxy.Close()
	out, err := s.Data.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, fmt.Errorf("making the screenshot file: %w", err)
	}
	defer func() {
		if cerr := out.Close(); err == nil && cerr != nil {
			err = fmt.Errorf("writing the screenshot: %w", cerr)
		}
	}()
	shot.Proxy, shot.Out = proxy.URL(), out
	if err := s.Browser.Screenshot(ctx, shot); err != nil {
		return proxy.Refusals(), err
	}
	if err := out.Sync(); err != nil {
		return proxy.Refusals(), fmt.Errorf("writing the screenshot: %w", err)
	}
	return proxy.Refusals(), nil
}

// removeFolder removes a capture's folder; what stays is removed with the
// process's work folder.
func (s *Screenshotter) removeFolder(folder string) {
	if err := proc.RemoveFolder(s.Data, folder); err != nil {
		s.Log.Warn("A screenshot's work folder could not be removed", "path", folder, "error", err.Error())
	}
}

// ShotOutcome is what became of one clipping.
type ShotOutcome int

const (
	Captured ShotOutcome = iota
	SkippedNotPublic
	SkippedDeleted
	ShotFailed
)

// errClippingGone is a clipping deleted for good while it was captured.
var errClippingGone = errors.New("the web clipping was deleted during the capture")

// ShotProgress is told what Run does, as it does it.
type ShotProgress struct {
	// Waiting (nil is allowed) is called when another run has to end first.
	Waiting func() error
	Found   func(n int) error
	// Item gets the error of a ShotFailed clipping. An error either returns
	// ends the run.
	Item func(url string, o ShotOutcome, err error) error
}

// ShotResult counts a run.
type ShotResult struct{ Total, Captured, Remaining int }

// Run captures up to limit clippings that have no screenshot, or with force
// up to limit of all of them, replacing screenshots (all when limit is not
// above 0). Each try is counted before it is made, and a clipping that fails
// keeps what it had, is logged and does not stop the others. A canceled ctx
// does: what it interrupts is not a failed capture.
//
// Runs take turns, the CLI's and the server's: two that chose the same
// clipping would each leave it a screenshot.
func (s *Screenshotter) Run(ctx context.Context, limit int64, force bool, p ShotProgress) (ShotResult, error) {
	var res ShotResult
	release, err := s.takeTurn(ctx, p.Waiting)
	if err != nil {
		return res, err
	}
	defer release()
	query := store.ClippingsNeedingScreenshot
	if force {
		query = store.ClippingsToRecapture
	}
	list, err := query(ctx, s.DB.Read(), limit)
	if err != nil {
		return res, err
	}
	res.Total = len(list)
	if err := p.Found(res.Total); err != nil || res.Total == 0 {
		return res, err
	}
	for _, c := range list {
		if err := s.DB.Write(ctx, func(tx *store.Tx) error {
			return store.IncrementScreenshotAttempts(tx.Context(), tx, c.ID, s.Now())
		}); err != nil {
			return res, err
		}
		outcome := Captured
		err := s.screenshot(ctx, c, force)
		switch {
		case err == nil:
			res.Captured++
		case ctx.Err() != nil:
			return res, ctx.Err()
		case errors.Is(err, netguard.ErrNotPublic):
			outcome = SkippedNotPublic
		case errors.Is(err, errClippingGone):
			outcome = SkippedDeleted
		default:
			outcome = ShotFailed
			s.Log.Error(fmt.Sprintf("Screenshot failed for WebClipping #%d", c.ID), "url", c.URL, "error", err.Error())
		}
		if err := p.Item(c.URL, outcome, err); err != nil {
			return res, err
		}
	}
	res.Remaining, err = store.CountClippingsNeedingScreenshot(ctx, s.DB.Read())
	return res, err
}

func (s *Screenshotter) takeTurn(ctx context.Context, waiting func() error) (release func(), err error) {
	release, ok, err := config.TryFlock(s.Data, config.ScreenshotsLock, false)
	if err != nil || ok {
		return release, err
	}
	if waiting != nil {
		if err := waiting(); err != nil {
			return nil, err
		}
	}
	return config.Flock(ctx, s.Data, config.ScreenshotsLock, false, config.LockRetry)
}

// screenshot captures one clipping and stores the picture.
func (s *Screenshotter) screenshot(ctx context.Context, c store.PendingClipping, force bool) error {
	var oldID int64
	var oldPath string
	var replaces bool
	if force {
		var err error
		if oldID, oldPath, replaces, err = store.LiveScreenshot(ctx, s.DB.Read(), c.ID); err != nil {
			return err
		}
	}
	// An error page must not replace a screenshot of the real one.
	file, done, err := s.Capture(ctx, c.URL, replaces)
	if err != nil {
		return err
	}
	defer done()
	if err := s.keep(ctx, c.ID, file, oldID); err != nil {
		return err
	}
	// The old file goes only once no live row names it. PHP ignores a delete
	// that fails; here it is logged.
	if replaces {
		s.remove(oldPath)
	}
	return nil
}

// keep stores the captured file as the clipping's screenshot and, in the same
// Write, trashes the one it replaces (oldID 0 is none), so a failure leaves
// the clipping the one it had.
func (s *Screenshotter) keep(ctx context.Context, clippingID int64, file string, oldID int64) error {
	info, err := s.Data.Stat(file)
	if err != nil {
		return fmt.Errorf("reading the screenshot: %w", err)
	}
	uuid, err := secret.UUID4(s.Rand)
	if err != nil {
		return err
	}
	rel, err := media.Place(s.Data, file, s.Now(), uuid, "png")
	if err != nil {
		return err
	}
	err = media.SyncFolders(s.Data, []string{rel})
	if err == nil {
		err = s.DB.Write(ctx, func(tx *store.Tx) error {
			// A delete for good has committed, or waits for this Write and
			// then finds the screenshot's row.
			if _, ok, err := store.WebClippingByIDWithTrashed(tx.Context(), tx, clippingID); err != nil || !ok {
				return cmp.Or(err, errClippingGone)
			}
			if _, err := store.AddMedia(tx.Context(), tx, store.NewMedia{
				MediableType: store.MediableWebClipping, MediableID: clippingID, Filename: uuid,
				OriginalFilename: "screenshot.png", MimeType: "image/png", Size: info.Size(), Path: rel,
				Type: store.MediaImage, Status: store.ProcessingComplete,
			}, s.Now()); err != nil {
				return err
			}
			if oldID == 0 {
				return nil
			}
			return store.SoftDeleteScreenshot(tx.Context(), tx, oldID, s.Now())
		})
	}
	if err != nil {
		s.remove(rel)
	}
	return err
}

// remove deletes a media file no row names (path as media.path holds it).
func (s *Screenshotter) remove(rel string) {
	if err := s.Removals.Remove(s.Data, "media/"+rel); err != nil && !errors.Is(err, fs.ErrNotExist) {
		s.Log.Warn("A screenshot file could not be removed", "path", rel, "error", err.Error())
	}
}
