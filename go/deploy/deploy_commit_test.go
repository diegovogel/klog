package deploy_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/testkit"
)

// Which commit deploy.sh deploys, up to where it needs a server: KLOG_COMMIT,
// else the checkout it lies in, and never Forge's FORGE_DEPLOY_COMMIT.
func TestDeploy_Commit(t *testing.T) {
	testkit.RequireTool(t, "bash", "git")
	checkout := t.TempDir()
	script := filepath.Join(checkout, "go", "deploy", "deploy.sh")
	if err := os.MkdirAll(filepath.Dir(script), 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, script, string(read(t, "deploy.sh")), 0o700)
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", checkout, "-c", "user.name=t", "-c", "user.email=t@klog.invalid",
			"-c", "commit.gpgsign=false", "-c", "core.hooksPath=" + os.DevNull}, args...)...)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + checkout}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("add", ".")
	git("commit", "-qm", "x")
	head := git("rev-parse", "HEAD")
	other := strings.Repeat("0123456789", 4)

	for _, c := range []struct {
		name, commit, dir, want string
	}{
		{"the checkout the script lies in", "", "", "deploy: commit " + head},
		{"KLOG_COMMIT", other, "", "deploy: commit " + other},
		{"a short id", head[:12], "", "not a full commit id"},
		{"a label", "Deploy Now", "", "not a full commit id"},
	} {
		cmd := exec.Command("bash", script)
		cmd.Dir = t.TempDir() // not the checkout
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + checkout, "FORGE_DEPLOY_COMMIT=" + other[1:] + "f",
			"KLOG_COMMIT=" + c.commit, "KLOG_HOME=" + filepath.Join(checkout, "absent")}
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), c.want) {
			t.Errorf("%s: %v, want a failure after %q:\n%s", c.name, err, c.want, out)
		}
	}
}
