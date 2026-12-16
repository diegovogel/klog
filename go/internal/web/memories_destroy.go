package web

import (
	"errors"
	"net/http"

	"github.com/diegovogel/klog/internal/memories"
	"github.com/diegovogel/klog/internal/store"
)

// destroyMemory is DELETE /memories/{memory} (routes/web.php):
// $memory->deleteWithRelations(), then back to the feed with the flash
// "Memory deleted." (D11: flashed, never shown). The binding has already
// answered 404 for a missing or trashed memory. Any signed-in member may
// delete any memory, as in PHP.
//
// A memory force-deleted (klog memories delete) after the binding read it
// is not an error: PHP's UPDATE then touches no row and still redirects.
func (s *Server) destroyMemory(w http.ResponseWriter, rq *Request) error {
	if err := memories.Delete(rq.R.Context(), s.memoriesDeps(), rq.Memory.ID); err != nil && !errors.Is(err, store.ErrNoMemory) {
		return err
	}
	if err := rq.Session.Flash("success", "Memory deleted."); err != nil {
		return err
	}
	return s.redirect(w, rq, "/")
}
