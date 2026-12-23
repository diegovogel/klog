package parity

import (
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/diegovogel/klog/parity/harness"
)

// pictureSet is one app's walk of the import comparison.
type pictureSet struct {
	base  string
	pages []page
}

type pictureJob struct {
	Base    string              `json:"base"`
	URL     string              `json:"url"`
	Status  int                 `json:"status"`
	Headers map[string]string   `json:"headers"`
	HTML    string              `json:"html"`
	Cookies []map[string]string `json:"cookies"`
	Out     string              `json:"out"`
}

// drawPictures draws every HTML page of both sets at 1280 and 375 pixels
// (browser/pictures.cjs, with the installed Playwright) into dir, and logs the
// pairs that are not the same pixel for pixel.
func drawPictures(t *testing.T, dir string, sets map[string]pictureSet) {
	t.Helper()
	dir, err := filepath.Abs(dir)
	if err != nil {
		t.Fatal(err)
	}
	node := requireTool(t, "node")
	var jobs []pictureJob
	var names []string
	for _, app := range slices.Sorted(maps.Keys(sets)) {
		set := sets[app]
		for i, p := range set.pages {
			if p.kind != "text/html" || p.status/100 == 3 {
				continue
			}
			out := filepath.Join(dir, app, fmt.Sprintf("%03d", i))
			writeFile(t, out+".html", []byte(p.body))
			headers := map[string]string{}
			for name := range p.header {
				headers[name] = p.header.Get(name)
			}
			job := pictureJob{Base: set.base, URL: set.base + p.path, Status: p.status, Headers: headers, HTML: out + ".html", Out: out}
			job.Cookies = []map[string]string{}
			for _, c := range p.cookies {
				job.Cookies = append(job.Cookies, map[string]string{"name": c.Name, "value": c.Value})
			}
			jobs = append(jobs, job)
			if app == "go" {
				names = append(names, fmt.Sprintf("%03d %s", i, p.name))
			}
		}
	}
	raw, err := json.Marshal(jobs)
	if err != nil {
		t.Fatal(err)
	}
	list := filepath.Join(dir, "jobs.json")
	writeFile(t, list, raw)
	mod, err := harness.ModuleDir()
	if err != nil {
		t.Fatal(err)
	}
	root, err := exec.Command(requireTool(t, "npm"), "root", "-g").Output()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(node, filepath.Join(mod, "parity", "browser", "pictures.cjs"), list)
	cmd.Env = append(os.Environ(), "NODE_PATH="+strings.TrimSpace(string(root)))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("pictures.cjs: %v\n%s", err, out)
	}
	same := 0
	for _, name := range names {
		index, _, _ := strings.Cut(name, " ")
		for _, width := range []int{1280, 375} {
			file := fmt.Sprintf("%s-%d.png", index, width)
			if diff := pictureDifference(t, filepath.Join(dir, "php", file), filepath.Join(dir, "go", file)); diff != "" {
				t.Logf("picture %s at %d px: %s", name, width, diff)
			} else {
				same++
			}
		}
	}
	t.Logf("pictures: %d of %d pairs are the same, in %s", same, 2*len(names), dir)
}

// pictureDifference says how two PNG files differ, or "".
func pictureDifference(t *testing.T, a, b string) string {
	t.Helper()
	read := func(path string) image.Image {
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		img, err := png.Decode(f)
		if err != nil {
			t.Fatal(err)
		}
		return img
	}
	x, y := read(a), read(b)
	if x.Bounds() != y.Bounds() {
		return fmt.Sprintf("PHP's is %v, Go's %v", x.Bounds().Size(), y.Bounds().Size())
	}
	n := 0
	var box image.Rectangle
	for py := range x.Bounds().Dy() {
		for px := range x.Bounds().Dx() {
			r1, g1, b1, a1 := x.At(px, py).RGBA()
			r2, g2, b2, a2 := y.At(px, py).RGBA()
			if r1 != r2 || g1 != g2 || b1 != b2 || a1 != a2 {
				n++
				box = box.Union(image.Rect(px, py, px+1, py+1))
			}
		}
	}
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("%d pixels differ, within %v", n, box)
}
