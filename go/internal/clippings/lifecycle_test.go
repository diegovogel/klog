package clippings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func TestFrameTree_Loaded(t *testing.T) {
	type step struct {
		method, params string
		loaded         bool // after this event
	}
	event := func(frame, loader, name string, loaded bool) step {
		return step{"Page.lifecycleEvent", `{"frameId":"` + frame + `","loaderId":"` + loader + `","name":"` + name + `"}`, loaded}
	}
	attached := func(frame, parent string, loaded bool) step {
		return step{"Page.frameAttached", `{"frameId":"` + frame + `","parentFrameId":"` + parent + `"}`, loaded}
	}
	started := func(frame string, loaded bool) step {
		return step{"Page.frameStartedLoading", `{"frameId":"` + frame + `"}`, loaded}
	}
	detached := func(frame, reason string, loaded bool) step {
		return step{"Page.frameDetached", `{"frameId":"` + frame + `","reason":"` + reason + `"}`, loaded}
	}
	for _, c := range []struct {
		name  string
		steps []step
	}{
		{"the blank document's events do not count", []step{
			event("T", "L0", "init", false), event("T", "L0", "networkAlmostIdle", false),
			event("T", "L1", "init", false), event("T", "L1", "load", false), event("T", "L1", "networkAlmostIdle", true),
		}},
		{"a page that navigates again is waited for again", []step{
			event("T", "L1", "init", false), event("T", "L1", "networkAlmostIdle", true),
			event("T", "L2", "init", false), event("T", "L2", "networkAlmostIdle", true),
		}},
		{"a frame that started loading is waited for, however deep", []step{
			attached("a", "T", false), started("a", false), attached("b", "a", false), started("b", false),
			event("T", "L1", "init", false), event("T", "L1", "networkAlmostIdle", false),
			event("a", "LA", "init", false), event("a", "LA", "networkAlmostIdle", false),
			event("b", "LB", "init", false), event("b", "LB", "networkAlmostIdle", true),
		}},
		{"a frame that never loaded is not", []step{
			attached("a", "T", false),
			event("T", "L1", "init", false), event("T", "L1", "networkAlmostIdle", true),
		}},
		{"a removed frame is forgotten, with what was in it", []step{
			attached("a", "T", false), started("a", false), attached("b", "a", false), started("b", false),
			event("T", "L1", "init", false), event("T", "L1", "networkAlmostIdle", false),
			detached("a", "remove", true),
		}},
		{"a frame that moved to another process stays", []step{
			attached("a", "T", false), started("a", false),
			event("T", "L1", "init", false), detached("a", "swap", false),
			event("T", "L1", "networkAlmostIdle", false),
			event("a", "LA", "networkAlmostIdle", true),
		}},
		{"a navigation drops the old document's frames", []step{
			attached("a", "T", false), started("a", false),
			event("T", "L1", "init", false), event("T", "L1", "networkAlmostIdle", false),
			{"Page.frameNavigated", `{"frame":{"id":"T","loaderId":"L1"}}`, true},
		}},
		{"events of unknown frames change nothing", []step{
			started("x", false), event("x", "L1", "networkAlmostIdle", false),
			{"Page.domContentEventFired", `{}`, false},
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			tree := frameTree{}
			tree.add("T", "", "L0")
			for i, s := range c.steps {
				if err := tree.apply(s.method, json.RawMessage(s.params)); err != nil {
					t.Fatal(err)
				}
				if got := tree.loaded("T", "L0"); got != s.loaded {
					t.Errorf("after step %d (%s %s) loaded is %v", i, s.method, s.params, got)
				}
			}
		})
	}
}

// TestFrameTree_FramesInACircleAreNotFollowedForEver: the ids come from the
// browser.
func TestFrameTree_FramesInACircleAreNotFollowedForEver(t *testing.T) {
	tree := frameTree{}
	tree.add("T", "a", "L1")
	tree.add("a", "T", "")
	for _, f := range tree {
		f.started, f.idle = true, true
	}
	if tree.loaded("T", "L0") {
		t.Error("loaded")
	}
	tree.removeChildren("T")
}

// FuzzCDPReader: whatever the browser writes, the connection ends with an
// error instead of failing the server.
func FuzzCDPReader(f *testing.F) {
	for _, s := range []string{
		"{\"id\":1,\"result\":{}}\x00", "{\"method\":\"Page.lifecycleEvent\",\"params\":{\"name\":1}}\x00",
		"\x00", "not json\x00", "{\"id\":1", `{"error":{"code":-1,"message":"no"},"id":1}` + "\x00",
		"{\"method\":\"Target.attachedToTarget\",\"params\":[]}\x00{\"id\":1,\"result\":null}\x00",
		`{"id":99,"result":{}}` + "\x00" + `{"id":1,"result":{"data":"not base64"}}` + "\x00",
		// Past the message limit, with and without an end.
		`{"id":1,"result":{"data":"` + strings.Repeat("A", 2<<10) + `"}}` + "\x00", strings.Repeat("A", 2<<10),
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, out []byte) {
		c := newCDP(bytes.NewReader(out), io.Discard, 1<<10, time.Second)
		p := &capture{conn: c, frames: frameTree{}}
		c.event = p.event
		ctx := context.Background()
		var reply struct{ Data []byte }
		_ = c.call(ctx, "", "Page.captureScreenshot", nil, &reply)
		err := c.waitFor(ctx, func() bool { return false })
		if err == nil || errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("the connection did not end: %v", err)
		}
	})
}
