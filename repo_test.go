package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fakeDriveRclone keeps remotes under $FAKE_RCLONE_ROOT and logs purge calls
const fakeDriveRclone = `#!/bin/sh
map() { echo "$FAKE_RCLONE_ROOT/${1%%:*}/${1#*:}"; }
case "$1" in
lsf) ls -1p "$(map "$3")" 2>/dev/null | grep /; exit 0;;
purge) echo "$*" >> "$FAKE_RCLONE_ROOT/log"; rm -rf "$(map "$3")";;
reveal) echo hunter2;;
*) exit 1;;
esac
`

func TestRepoDelete(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "rclone"), []byte(fakeDriveRclone), 0o755)
	t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_RCLONE_ROOT", root)
	t.Setenv("GROTTO_REMOTE", "gdrive")
	t.Setenv("GROTTO_LFS_REMOTE", "crypt")
	conf := filepath.Join(root, "rclone.conf")
	os.WriteFile(conf, []byte("[crypt]\ntype = crypt\npassword = OBSCURED\n"), 0o600)
	t.Setenv("RCLONE_CONFIG", conf)
	repo, lfs := filepath.Join(root, "gdrive/Grotto/git/notes"), filepath.Join(root, "crypt/notes")
	os.MkdirAll(repo, 0o755)
	os.MkdirAll(lfs, 0o755)
	t.Chdir(t.TempDir())

	for _, bad := range []string{"", "..", "a/b", "missing"} {
		if err := repoDelete(bad, strings.NewReader("hunter2\n"+bad+"\n"), &bytes.Buffer{}); err == nil {
			t.Fatalf("%q was accepted", bad)
		}
	}
	if err := repoDelete("notes", strings.NewReader("wrong\nnotes\n"), &bytes.Buffer{}); err == nil {
		t.Fatal("wrong password was accepted")
	}
	if err := repoDelete("notes", strings.NewReader("hunter2\nnope\n"), &bytes.Buffer{}); err == nil {
		t.Fatal("wrong name was accepted")
	}
	if _, err := os.Stat(repo); err != nil {
		t.Fatal("repo removed after an aborted delete")
	}
	if err := repoDelete("notes", strings.NewReader("hunter2\nnotes\n"), &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	log, _ := os.ReadFile(filepath.Join(root, "log"))
	if _, err := os.Stat(repo); err == nil || !strings.Contains(string(log), "--drive-use-trash=true gdrive:Grotto/git/notes") || !strings.Contains(string(log), "crypt:notes") {
		t.Fatalf("repo or LFS not trashed, log:\n%s", log)
	}
}

func TestNestedRepos(t *testing.T) {
	dir := t.TempDir()
	sh := func(d string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = d
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	sub := filepath.Join(dir, "inner")
	os.MkdirAll(sub, 0o755)
	sh(sub, "init", "-q")
	os.WriteFile(filepath.Join(sub, "f"), []byte("x"), 0o644)
	sh(sub, "add", "f")
	sh(sub, "commit", "-qm", "inner")
	sh(dir, "init", "-q")
	sh(dir, "add", "-A")
	t.Chdir(dir)
	var out bytes.Buffer
	warnNested(&out)
	if !strings.Contains(out.String(), "warning: inner has its own .git") {
		t.Fatalf("no warning, got %q", out.String())
	}
}
