package deploy_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// backupRun is backup-nightly.sh in a folder with stand-ins for klog, aws and
// sendmail, which write down what they were asked.
type backupRun struct {
	t         *testing.T
	home, bin string
}

func newBackupRun(t *testing.T) *backupRun {
	b := &backupRun{t: t, home: t.TempDir(), bin: t.TempDir()}
	for _, dir := range []string{"backups"} {
		if err := os.MkdirAll(filepath.Join(b.home, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	calls := filepath.Join(b.home, "calls")
	write(t, filepath.Join(b.home, "klog.env"), "KLOG_MAIL_FROM=klog@example.com\nKLOG_MAINTAINER_EMAIL = \"o'wner@example.com\" \n", 0o600)
	write(t, filepath.Join(b.bin, "date"), "#!/bin/sh\necho 2027-01-02\n", 0o700)
	write(t, filepath.Join(b.home, "backup.env"), "BACKUP_TARGET=s3://bucket/klog\nBACKUP_ENDPOINT=https://store.example.com\nAWS_ACCESS_KEY_ID=key-1\n", 0o600)
	write(t, filepath.Join(b.home, "klog"), "#!/bin/sh\n[ -z \"$KLOG_HOME$KLOG_DATA_DIR\" ] || { echo settings of the shell >&2; exit 1; }\n[ ! -e \"$4\" ] || { echo exists >&2; exit 1; }\necho \"klog $*\" >>"+calls+"\nmkdir -p \"$4/media\" && echo copy >\"$4/klog.sqlite\"\n", 0o700)
	write(t, filepath.Join(b.bin, "aws"), "#!/bin/sh\necho \"aws $* as $AWS_ACCESS_KEY_ID\" >>"+calls+"\nif [ -e "+b.home+"/aws-fails ]; then echo 'upload failed: no such bucket' >&2; exit 1; fi\n", 0o700)
	write(t, filepath.Join(b.bin, "sendmail"), "#!/bin/sh\necho \"$*\" >"+b.home+"/mail\ncat >>"+b.home+"/mail\n", 0o700)
	return b
}

func (b *backupRun) run() (out string, ok bool) {
	script, err := filepath.Abs("backup-nightly.sh")
	if err != nil {
		b.t.Fatal(err)
	}
	cmd := exec.Command("bash", script)
	cmd.Env = append(os.Environ(), "KLOG_HOME="+b.home, "KLOG_DATA_DIR=/rehearsal", "PATH="+b.bin+":"+os.Getenv("PATH"))
	raw, err := cmd.CombinedOutput()
	return string(raw), err == nil
}

func (b *backupRun) read(name string) string {
	raw, err := os.ReadFile(filepath.Join(b.home, name))
	if err != nil && !os.IsNotExist(err) {
		b.t.Fatal(err)
	}
	return string(raw)
}

func TestBackup_CopiesTheMediaThenTheDatabase(t *testing.T) {
	b := newBackupRun(t)
	old, recent := filepath.Join(b.home, "backups", "nightly-old.sqlite"), filepath.Join(b.home, "backups", "nightly-recent.sqlite")
	kept := filepath.Join(b.home, "backups", "before-deploy.sqlite")
	for file, age := range map[string]string{old: "40 days ago", recent: "20 days ago", kept: "40 days ago"} {
		write(t, file, "x", 0o600)
		if out, err := exec.Command("touch", "-d", age, file).CombinedOutput(); err != nil {
			t.Fatalf("touch: %v %s", err, out)
		}
	}
	// Twice, over what a run that was cut off left: every run takes a new copy.
	if err := os.MkdirAll(filepath.Join(b.home, "backups", "nightly.partial", "copy", "media"), 0o700); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if out, ok := b.run(); !ok || !strings.Contains(out, "backup ok: backups/nightly-") {
			t.Fatalf("ok %v:\n%s", ok, out)
		}
	}
	lines := strings.Split(strings.TrimSpace(b.read("calls")), "\n")
	want := []string{
		"klog --env-file=klog.env backup --media backups/nightly.partial/copy",
		"s3 sync backups/nightly.partial/copy/media s3://bucket/klog/media --only-show-errors",
		"s3 cp backups/nightly-2027-01-02.sqlite s3://bucket/klog/database/nightly-2027-01-02.sqlite --only-show-errors",
	}
	want = append(want, want...)
	if len(lines) != len(want) {
		t.Fatalf("%d calls, want %d:\n%s", len(lines), len(want), b.read("calls"))
	}
	for i, line := range lines {
		if !strings.Contains(line, want[i]) || i%3 > 0 && !(strings.Contains(line, "--endpoint-url https://store.example.com") && strings.HasSuffix(line, " as key-1")) {
			t.Errorf("call %d is %q, want %q", i, line, want[i])
		}
		if strings.Contains(line, "--delete") {
			t.Errorf("%q deletes off the server", line)
		}
	}
	today := filepath.Join(b.home, "backups", "nightly-2027-01-02.sqlite")
	for file, want := range map[string]bool{old: false, recent: true, kept: true, today: true, filepath.Join(b.home, "backups", "nightly.partial"): false} {
		if _, err := os.Stat(file); (err == nil) != want {
			t.Errorf("%s is there: %v, want %v", filepath.Base(file), err == nil, want)
		}
	}
	if mail := b.read("mail"); mail != "" {
		t.Errorf("a good backup sent a mail:\n%s", mail)
	}
}

func TestBackup_AFailureIsMailed(t *testing.T) {
	b := newBackupRun(t)
	write(t, filepath.Join(b.home, "aws-fails"), "", 0o600)
	old := filepath.Join(b.home, "backups", "nightly-old.sqlite")
	write(t, old, "x", 0o600)
	if out, err := exec.Command("touch", "-d", "40 days ago", old).CombinedOutput(); err != nil {
		t.Fatalf("touch: %v %s", err, out)
	}
	out, ok := b.run()
	if ok || !strings.Contains(out, "no such bucket") || strings.Contains(out, "backup ok") {
		t.Errorf("ok %v:\n%s", ok, out)
	}
	mail := b.read("mail")
	for _, want := range []string{"-i -f klog@example.com -- o'wner@example.com\n", "To: o'wner@example.com\n", "Subject: Klog backup failed\n", "failed (exit 1) while uploading the media."} {
		if !strings.Contains(mail, want) {
			t.Errorf("no %q in the mail:\n%s", want, mail)
		}
	}
	if strings.Contains(mail, "no such bucket") {
		t.Errorf("the mail has the messages of the tools:\n%s", mail)
	}
	if _, err := os.Stat(filepath.Join(b.home, "backups", "nightly.partial")); !os.IsNotExist(err) {
		t.Errorf("the links to the media are still there: %v", err)
	}
	if strings.Contains(b.read("calls"), "/database/") {
		t.Error("the database went up without its media")
	}
	if _, err := os.Stat(old); err != nil {
		t.Error("a failed backup deleted an old copy")
	}
	if b.read("backups/nightly-2027-01-02.sqlite") != "copy\n" {
		t.Error("a failed upload lost the copy on this disk")
	}
}

// Without klog.env nobody can be mailed, and the reason still has to show.
func TestBackup_NoKlogSettingsSaysWhy(t *testing.T) {
	b := newBackupRun(t)
	if err := os.Remove(filepath.Join(b.home, "klog.env")); err != nil {
		t.Fatal(err)
	}
	if out, ok := b.run(); ok || !strings.Contains(out, "in klog.env") {
		t.Errorf("ok %v:\n%s", ok, out)
	}
}

func TestBackup_NoSettingsIsAFailure(t *testing.T) {
	b := newBackupRun(t)
	if err := os.Remove(filepath.Join(b.home, "backup.env")); err != nil {
		t.Fatal(err)
	}
	if out, ok := b.run(); ok || !strings.Contains(b.read("mail"), "backup.env") {
		t.Errorf("ok %v:\n%s\nmail:\n%s", ok, out, b.read("mail"))
	}
}

// Bash shows the line it cannot read, and that line can hold the key.
func TestBackup_AMistakeInTheSettingsShowsNoKey(t *testing.T) {
	b := newBackupRun(t)
	for _, settings := range []string{"AWS_SECRET_ACCESS_KEY=(secret-1\n", "AWS_SECRET_ACCESS_KEY = secret-1\nBACKUP_TARGET=s3://bucket/klog\n"} {
		write(t, filepath.Join(b.home, "backup.env"), settings, 0o600)
		out, ok := b.run()
		if mail := b.read("mail"); ok || !strings.Contains(mail, "while reading backup.env") || !strings.Contains(out, "while reading backup.env") || strings.Contains(out+mail, "secret-1") {
			t.Errorf("%q: ok %v:\n%s\nmail:\n%s", settings, ok, out, mail)
		}
	}
	if calls := b.read("calls"); calls != "" {
		t.Errorf("it went on:\n%s", calls)
	}
}

func TestBackup_NobodyToMailIsAFailure(t *testing.T) {
	b := newBackupRun(t)
	write(t, filepath.Join(b.home, "klog.env"), "KLOG_MAIL_FROM=klog@example.com\nKLOG_MAINTAINER_EMAIL=\n", 0o600)
	if out, ok := b.run(); ok || !strings.Contains(out, "while looking for KLOG_MAINTAINER_EMAIL") || b.read("calls") != "" {
		t.Errorf("ok %v:\n%s", ok, out)
	}
}

func TestBackup_NoRoomForTheLogIsMailed(t *testing.T) {
	b := newBackupRun(t)
	write(t, filepath.Join(b.bin, "mktemp"), "#!/bin/sh\nexit 1\n", 0o700)
	if out, ok := b.run(); ok || !strings.Contains(b.read("mail"), "while making a log file") {
		t.Errorf("ok %v:\n%s\nmail:\n%s", ok, out, b.read("mail"))
	}
}
