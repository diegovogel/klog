package clippings

import (
	"encoding/json"
	"fmt"
)

// When a page has loaded, as Puppeteer's waitUntil "networkidle2" decides it
// (PHP's waitUntilNetworkIdle(false)): the main frame's new document, and
// every frame under it that started loading, reported networkAlmostIdle.

type frameState struct {
	parent  string
	loader  string // the document the events are of
	idle    bool   // that document reported networkAlmostIdle
	started bool   // it started loading at least once
}

// frameTree follows the page's frames from the Page events of every session.
// A frame has one id, whichever process renders it.
type frameTree map[string]*frameState

func (t frameTree) add(id, parent, loader string) {
	if f := t[id]; f != nil {
		f.parent = parent
		return
	}
	t[id] = &frameState{parent: parent, loader: loader}
}

// removeChildren forgets every frame under id.
func (t frameTree) removeChildren(id string) {
	for child, f := range t {
		if f.parent == id && child != id {
			delete(t, child)
			t.removeChildren(child)
		}
	}
}

// apply takes one event. Other events than those of frames change nothing.
func (t frameTree) apply(method string, params json.RawMessage) error {
	switch method {
	case "Page.frameAttached", "Page.frameDetached", "Page.frameNavigated", "Page.frameStartedLoading", "Page.lifecycleEvent":
	default:
		return nil
	}
	var p struct {
		FrameID       string `json:"frameId"`
		ParentFrameID string `json:"parentFrameId"`
		Reason        string `json:"reason"`
		LoaderID      string `json:"loaderId"`
		Name          string `json:"name"`
		Frame         struct {
			ID string `json:"id"`
		} `json:"frame"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return fmt.Errorf("%s: %w", method, err)
	}
	switch method {
	case "Page.frameAttached":
		t.add(p.FrameID, p.ParentFrameID, "")
	case "Page.frameDetached":
		// "swap" moves the frame to another process: it stays.
		if p.Reason != "swap" {
			t.removeChildren(p.FrameID)
			delete(t, p.FrameID)
		}
	case "Page.frameNavigated":
		t.removeChildren(p.Frame.ID)
	case "Page.frameStartedLoading":
		if f := t[p.FrameID]; f != nil {
			f.started = true
		}
	case "Page.lifecycleEvent":
		if f := t[p.FrameID]; f != nil {
			switch p.Name {
			case "init":
				f.loader, f.idle = p.LoaderID, false
			case "networkAlmostIdle":
				f.idle = true
			}
		}
	}
	return nil
}

// loaded reports whether the main frame holds another document than
// initial's and it and its frames are done.
func (t frameTree) loaded(main, initial string) bool {
	f := t[main]
	return f != nil && f.loader != initial && t.allIdle(main, len(t))
}

// allIdle reports whether id and every frame under it that started loading
// are idle.
func (t frameTree) allIdle(id string, depth int) bool {
	if depth < 0 || !t[id].idle {
		return false
	}
	for child, f := range t {
		if f.parent == id && child != id && f.started && !t.allIdle(child, depth-1) {
			return false
		}
	}
	return true
}
