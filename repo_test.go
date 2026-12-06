package main

import (
	"bufio"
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

// A push to a repo missing on Drive asks first: y keeps origin, n redirects it, an empty answer fails
func TestEnsureRemote(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "rclone"), []byte(fakeDriveRclone), 0o755)
	t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_RCLONE_ROOT", root)
	t.Setenv("GROTTO_REMOTE", "gdrive")
	os.MkdirAll(filepath.Join(root, "gdrive/Grotto/git/old"), 0o755)
	dir := t.TempDir()
	t.Chdir(dir)
	exec.Command("git", "init", "-q").Run()
	exec.Command("git", "remote", "add", "origin", "gcrypt::rclone://gdrive:Grotto/git/new").Run()
	ask := func(input string) (string, error) {
		err := ensureRemote(bufio.NewReader(strings.NewReader(input)), &bytes.Buffer{})
		url, _ := git("remote", "get-url", "origin")
		return url, err
	}
	if url, err := ask("y\n"); err != nil || !strings.HasSuffix(url, "/new") {
		t.Fatalf("y: %v %s", err, url)
	}
	if _, err := ask("n\n\n"); err == nil || !strings.Contains(err.Error(), "failed to push") {
		t.Fatalf("empty answer: %v", err)
	}
	if _, err := ask("n\nmissing\n"); err == nil || !strings.Contains(err.Error(), "failed to push") {
		t.Fatalf("unknown repo: %v", err)
	}
	if url, err := ask("n\nold\n"); err != nil || url != "gcrypt::rclone://gdrive:Grotto/git/old" {
		t.Fatalf("redirect: %v %s", err, url)
	}
	// origin now exists on Drive, so no question is asked
	if url, err := ask(""); err != nil || !strings.HasSuffix(url, "/old") {
		t.Fatalf("existing: %v %s", err, url)
	}
}
