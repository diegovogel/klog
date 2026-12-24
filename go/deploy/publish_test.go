// Package deploy_test runs the server scripts of this folder.
package deploy_test

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fakeGh stands in for gh: it records each call, and answers "release view"
// with GH_VIEW (unset: no such release) and "release list" with GH_LIST's
// lines, which are what publish.sh's --jq makes of GitHub's answer.
const fakeGh = `#!/bin/sh
echo "$1 $2 $3" >>"$GH_LOG"
case "$1 $2" in
"release view")
	[ -n "$GH_VIEW" ] || { echo "release not found" >&2; exit 1; }
	echo "$GH_VIEW" ;;
"release list") cat "$GH_LIST" ;;
"release delete") [ "$3" != "$GH_GONE" ] || exit 1 ;;
esac
`

func tag(n int) string { return fmt.Sprintf("go-%040x", n) }

// publish runs publish.sh for commit number 1000 and returns the gh calls
// that change something. list is the releases GitHub has after the publish.
func publish(t *testing.T, view, gone, sums string, list []string) ([]string, string, error) {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	dir := t.TempDir()
	binary := []byte("klog")
	if sums == "" {
		sums = fmt.Sprintf("%x  klog-linux-amd64\n", sha256.Sum256(binary))
	}
	for name, content := range map[string]string{
		"gh": fakeGh, "klog-linux-amd64": string(binary), "SHA256SUMS": sums,
		"list": strings.Join(append(list, ""), "\n"), "log": "",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(bash, "publish.sh", dir, strings.TrimPrefix(tag(1000), "go-"))
	cmd.Env = []string{
		"PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH"),
		"GH_LOG=" + filepath.Join(dir, "log"), "GH_LIST=" + filepath.Join(dir, "list"),
		"GH_VIEW=" + view, "GH_GONE=" + gone,
	}
	out, err := cmd.CombinedOutput()
	log, readErr := os.ReadFile(filepath.Join(dir, "log"))
	if readErr != nil {
		t.Fatal(readErr)
	}
	var changes []string
	for _, line := range strings.Split(strings.TrimSpace(string(log)), "\n") {
		if strings.HasPrefix(line, "release create") || strings.HasPrefix(line, "release delete") {
			changes = append(changes, line)
		}
	}
	return changes, string(out), err
}

func TestPublish_Release(t *testing.T) {
	created := "release create " + tag(1000)
	for _, c := range []struct {
		name, view string
		want       []string
	}{
		{"none yet", "", []string{created}},
		{"already published", "false", nil},
		{"a draft a cut off run left", "true", []string{"release delete " + tag(1000), created}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, out, err := publish(t, c.view, "", "", nil)
			if err != nil || !slices.Equal(got, c.want) {
				t.Errorf("changes %q, want %q (error %v)\n%s", got, c.want, err, out)
			}
		})
	}
}

func TestPublish_WrongChecksumPublishesNothing(t *testing.T) {
	got, out, err := publish(t, "", "", strings.Repeat("0", 64)+"  klog-linux-amd64\n", nil)
	if err == nil || len(got) != 0 {
		t.Errorf("changes %q and error %v, want none and an error\n%s", got, err, out)
	}
}

// Of 33 published releases of this kind the three oldest go, whatever order
// GitHub lists them in. Other releases and drafts are not counted or touched.
func TestPublish_Prune(t *testing.T) {
	var list []string
	for i := range 33 {
		n := (i * 7) % 33 // every number once, out of order
		list = append(list, fmt.Sprintf("2026-01-01T00:%02d:00Z\t%s\tfalse", n, tag(n)))
	}
	list = append(list,
		"2020-01-01T00:00:00Z\tv1.0.0\tfalse",
		"2020-01-01T00:00:00Z\tgo-nightly\tfalse",
		"2020-01-01T00:00:00Z\t"+tag(99)+"\ttrue")
	// The middle one is already gone, as when two runs prune at once.
	got, out, err := publish(t, "false", tag(1), "", list)
	want := []string{"release delete " + tag(2), "release delete " + tag(1), "release delete " + tag(0)}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("changes %q, want %q (error %v)\n%s", got, want, err, out)
	}
	if !strings.Contains(out, "::warning::could not delete the old release "+tag(1)) {
		t.Errorf("no warning for the release that was gone:\n%s", out)
	}
}
