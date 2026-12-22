package clippings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// One capture, as Browsershot's browser.cjs takes it with the options
// ScreenshotService sets.

var (
	errCrashed = errors.New("the page crashed")
	errDialog  = errors.New("the page opened a dialog")
)

// The overlay CSS and script are added the way Puppeteer's addStyleTag and
// addScriptTag do it: a style the page's policy blocks fails the capture,
// and a blocked script only does not run. Both give back their element,
// which insert then hands to the page's own world.
const (
	addStyle = `async function(content) {
	return await new Promise((resolve, reject) => {
		const element = document.createElement('style');
		element.appendChild(document.createTextNode(content));
		element.addEventListener('load', () => resolve(element), {once: true});
		element.addEventListener('error', event => reject(new Error(event.message ?? 'Could not load style')), {once: true});
		document.head.appendChild(element);
	});
}`
	addScript = `async function(content) {
	return await new Promise((resolve, reject) => {
		const element = document.createElement('script');
		element.type = 'text/javascript';
		element.text = content;
		element.addEventListener('error', event => reject(new Error(event.message ?? 'Could not load script')), {once: true});
		document.head.appendChild(element);
		resolve(element);
	});
}`
)

type object = map[string]any

type capture struct {
	conn    *cdpConn
	session string // the page's
	frames  frameTree
	main    string // the main frame's id

	// The page's last navigation request and the status it got.
	request  string
	statuses map[string]int
}

func capturePage(ctx context.Context, conn *cdpConn, s Shot, navigation time.Duration) ([]byte, error) {
	p := &capture{conn: conn, frames: frameTree{}, statuses: map[string]int{}}
	conn.event = p.event
	if err := conn.call(ctx, "", "Browser.setDownloadBehavior", object{"behavior": "deny"}, nil); err != nil {
		return nil, err
	}
	initial, err := p.open(ctx)
	if err != nil {
		return nil, err
	}
	if err := p.navigate(ctx, s.URL, initial, navigation); err != nil {
		return nil, err
	}
	if s.RefuseErrorPage {
		// PHP's message (browser.cjs's UnsuccessfulResponse).
		status, ok := p.statuses[p.request]
		if !ok {
			return nil, fmt.Errorf("The given url `%s` gave no response", s.URL)
		}
		if status >= 400 && status <= 599 {
			return nil, fmt.Errorf("The given url `%s` responds with code %d", s.URL, status)
		}
	}
	if !s.Plain {
		if err := p.dismissOverlays(ctx); err != nil {
			return nil, err
		}
		if err := conn.sleep(ctx, overlayDelay); err != nil {
			return nil, err
		}
	}
	var shot struct {
		Data []byte `json:"data"` // base64 in the message
	}
	err = conn.call(ctx, p.session, "Page.captureScreenshot",
		object{"format": "png", "captureBeyondViewport": !s.Plain, "fromSurface": true}, &shot)
	if err != nil {
		return nil, err
	}
	if len(shot.Data) == 0 {
		return nil, errors.New("Page.captureScreenshot: an empty picture")
	}
	return shot.Data, nil
}

// prepare sends what every page and frame process gets before it loads
// anything.
func (p *capture) prepare(session string) error {
	for _, c := range []struct {
		method string
		params object
	}{
		{"Target.setAutoAttach", object{"autoAttach": true, "waitForDebuggerOnStart": true, "flatten": true}},
		{"Page.enable", nil},
		{"Page.setLifecycleEventsEnabled", object{"enabled": true}},
		{"Inspector.enable", nil},
		{"Emulation.setUserAgentOverride", object{"userAgent": userAgent}},
	} {
		var params any
		if c.params != nil {
			params = c.params
		}
		if _, err := p.conn.post(session, c.method, params); err != nil {
			return err
		}
	}
	return nil
}

// open makes the page and returns the id of its blank document.
func (p *capture) open(ctx context.Context) (initial string, err error) {
	var target struct {
		TargetID string `json:"targetId"`
	}
	if err := p.conn.call(ctx, "", "Target.createTarget", object{"url": "about:blank"}, &target); err != nil {
		return "", err
	}
	var attached struct {
		SessionID string `json:"sessionId"`
	}
	err = p.conn.call(ctx, "", "Target.attachToTarget", object{"targetId": target.TargetID, "flatten": true}, &attached)
	if err != nil {
		return "", err
	}
	p.session = attached.SessionID

	var tree struct {
		FrameTree struct {
			Frame struct {
				ID       string `json:"id"`
				LoaderID string `json:"loaderId"`
			} `json:"frame"`
		} `json:"frameTree"`
	}
	if err := p.conn.call(ctx, p.session, "Page.getFrameTree", nil, &tree); err != nil {
		return "", err
	}
	p.main = tree.FrameTree.Frame.ID
	p.frames.add(p.main, "", tree.FrameTree.Frame.LoaderID)
	if err := p.prepare(p.session); err != nil {
		return "", err
	}
	for _, c := range []struct {
		method string
		params object
	}{
		{"Emulation.setDeviceMetricsOverride", object{
			"width": viewportWidth, "height": viewportHeight, "deviceScaleFactor": 1, "mobile": false,
			"screenOrientation": object{"angle": 0, "type": "portraitPrimary"},
		}},
		{"Emulation.setTouchEmulationEnabled", object{"enabled": false}},
		{"Network.enable", object{}},
		// Documents only, to answer a request for a password: see event.
		{"Fetch.enable", object{"handleAuthRequests": true, "patterns": []object{{"resourceType": "Document"}}}},
	} {
		if err := p.conn.call(ctx, p.session, c.method, c.params, nil); err != nil {
			return "", err
		}
	}
	return tree.FrameTree.Frame.LoaderID, nil
}

func (p *capture) navigate(ctx context.Context, url, initial string, timeout time.Duration) error {
	navCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	expired := func(err error) error {
		if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("Navigation timeout of %d ms exceeded: %w", timeout.Milliseconds(), err)
		}
		return err
	}
	var nav struct {
		ErrorText string `json:"errorText"`
	}
	if err := p.conn.call(navCtx, p.session, "Page.navigate", object{"url": url}, &nav); err != nil {
		return expired(err)
	}
	// An error status with no body gets Chromium's own error page, which
	// Puppeteer waits for and captures.
	if nav.ErrorText != "" && nav.ErrorText != "net::ERR_HTTP_RESPONSE_CODE_FAILURE" {
		return fmt.Errorf("%s at %s", nav.ErrorText, url)
	}
	return expired(p.conn.waitFor(navCtx, func() bool { return p.frames.loaded(p.main, initial) }))
}

func (p *capture) dismissOverlays(ctx context.Context) error {
	var world struct {
		ExecutionContextID int `json:"executionContextId"`
	}
	err := p.conn.call(ctx, p.session, "Page.createIsolatedWorld",
		object{"frameId": p.main, "worldName": "klog", "grantUniveralAccess": true}, &world)
	if err != nil {
		return err
	}
	for _, step := range []struct{ function, content string }{{addStyle, overlayCSS}, {addScript, overlayScript}} {
		if err := p.insert(ctx, world.ExecutionContextID, step.function, step.content); err != nil {
			return err
		}
	}
	return nil
}

// insert adds one element and hands it to the page's own world, as Puppeteer
// does (transferHandle). PHP fails a capture whose script clicked a button
// that left the page, and this hand-over is where: the browser holds these
// commands back while it navigates, and the element is then gone. Without it
// the next page, or an error page, would be kept as the clipping's picture.
func (p *capture) insert(ctx context.Context, world int, function, content string) error {
	var reply struct {
		Result struct {
			ObjectID string `json:"objectId"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text      string `json:"text"`
			Exception struct {
				Description string `json:"description"`
			} `json:"exception"`
		} `json:"exceptionDetails"`
	}
	err := p.conn.call(ctx, p.session, "Runtime.callFunctionOn", object{
		"functionDeclaration": function, "executionContextId": world,
		"arguments":    []object{{"value": content}},
		"awaitPromise": true, "userGesture": true, "returnByValue": false,
	}, &reply)
	if err != nil {
		return err
	}
	if e := reply.ExceptionDetails; e != nil {
		return fmt.Errorf("adding to the page: %s %s", e.Text, e.Exception.Description)
	}
	element := object{"objectId": reply.Result.ObjectID}
	var described struct {
		Node struct {
			BackendNodeID int `json:"backendNodeId"`
		} `json:"node"`
	}
	if err := p.conn.call(ctx, p.session, "DOM.describeNode", element, &described); err != nil {
		return err
	}
	// Without a context the node is resolved in the page's own world.
	resolve := object{"backendNodeId": described.Node.BackendNodeID}
	if err := p.conn.call(ctx, p.session, "DOM.resolveNode", resolve, nil); err != nil {
		return err
	}
	return p.conn.call(ctx, p.session, "Runtime.releaseObject", element, nil)
}

// event follows the frames, the page's navigation requests and the processes
// that join.
func (p *capture) event(session, method string, params json.RawMessage) error {
	switch method {
	case "Inspector.targetCrashed":
		// A frame's process that crashes leaves a hole in the page.
		if session == p.session {
			return errCrashed
		}
	case "Fetch.requestPaused", "Fetch.authRequired":
		var paused struct {
			RequestID string `json:"requestId"`
		}
		if err := json.Unmarshal(params, &paused); err != nil {
			return fmt.Errorf("%s: %w", method, err)
		}
		command, answer := "Fetch.continueRequest", object{"requestId": paused.RequestID}
		// Full Chrome fails a page that asks for a password. PHP's headless
		// shell shows what the server sent with the question.
		if method == "Fetch.authRequired" {
			command = "Fetch.continueWithAuth"
			answer["authChallengeResponse"] = object{"response": "CancelAuth"}
		}
		_, err := p.conn.post(session, command, answer)
		return err
	case "Page.javascriptDialogOpening":
		// It blocks the page, and nothing here answers it.
		return errDialog
	case "Target.attachedToTarget":
		var a struct {
			SessionID  string `json:"sessionId"`
			TargetInfo struct {
				Type string `json:"type"`
			} `json:"targetInfo"`
		}
		if err := json.Unmarshal(params, &a); err != nil {
			return fmt.Errorf("%s: %w", method, err)
		}
		// A frame of another site runs in a process of its own.
		if a.TargetInfo.Type == "iframe" {
			if err := p.prepare(a.SessionID); err != nil {
				return err
			}
		}
		// Everything attached waits for this, whatever it is.
		_, err := p.conn.post(a.SessionID, "Runtime.runIfWaitingForDebugger", nil)
		return err
	case "Network.requestWillBeSent", "Network.responseReceived":
		if session != p.session {
			return nil
		}
		var n struct {
			RequestID string `json:"requestId"`
			LoaderID  string `json:"loaderId"`
			FrameID   string `json:"frameId"`
			Type      string `json:"type"`
			Response  struct {
				Status int `json:"status"`
			} `json:"response"`
		}
		if err := json.Unmarshal(params, &n); err != nil {
			return fmt.Errorf("%s: %w", method, err)
		}
		// A navigation's request is the one its document is named by.
		if n.RequestID != n.LoaderID || n.FrameID != p.main || n.Type != "Document" {
			return nil
		}
		if method == "Network.requestWillBeSent" {
			p.request = n.RequestID
		} else {
			p.statuses[n.RequestID] = n.Response.Status
		}
		return nil
	}
	return p.frames.apply(method, params)
}
