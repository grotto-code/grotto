package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestFreeName(t *testing.T) {
	taken := map[string]bool{"cv.pdf": true, "cv (2).pdf": true, "notes": true}
	if got := freeName("docs/cv.pdf", taken); got != "docs/cv (3).pdf" {
		t.Fatalf("got %q", got)
	}
	if got := freeName("notes", taken); got != "notes (2)" {
		t.Fatalf("got %q", got)
	}
}

func TestTakeFlags(t *testing.T) {
	rest, ans := takeFlags([]string{"a.txt", "--skip", "b"}, map[string]string{"--skip": "s"})
	if ans != "s" || strings.Join(rest, ",") != "a.txt,b" {
		t.Fatalf("%v %q", rest, ans)
	}
}

// A and B share a bare origin; B pushes first, so A's push must stop and ask
func TestPushStopsOnDivergedDrive(t *testing.T) {
	root := t.TempDir()
	bare := filepath.Join(root, "origin.git")
	a, b := filepath.Join(root, "a"), filepath.Join(root, "b")
	sh := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	commit := func(dir, file string) {
		os.WriteFile(filepath.Join(dir, file), []byte(file), 0o644)
		sh(dir, "add", file)
		sh(dir, "commit", "-qm", "add "+file)
	}
	sh(root, "init", "-q", "--bare", "-b", "main", bare)
	sh(root, "init", "-q", "-b", "main", a)
	commit(a, "README")
	sh(a, "remote", "add", "origin", bare)
	sh(a, "push", "-q", "origin", "main")
	sh(root, "clone", "-q", bare, b)
	commit(b, "from-b.txt")
	sh(b, "push", "-q", "origin", "main")
	commit(a, "from-a.txt")

	t.Chdir(a)
	var out bytes.Buffer
	if err := push(nil, strings.NewReader("a\n"), &out); err == nil || !strings.Contains(out.String(), "Drive has commits on main") {
		t.Fatalf("abort expected, got %v\n%s", err, out.String())
	}
	if err := push(nil, strings.NewReader("f\nnope\n"), &out); err == nil {
		t.Fatal("force went through without typing force")
	}
	if err := push(nil, strings.NewReader("p\n"), &out); err != nil {
		t.Fatal(err)
	}
	// both commits are now on origin, B's first
	log := sh(a, "log", "--format=%s", "origin/main")
	if !strings.HasPrefix(log, "add from-a.txt\nadd from-b.txt") {
		t.Fatalf("origin log:\n%s", log)
	}
	out.Reset()
	if err := push(nil, strings.NewReader(""), &out); err != nil || !strings.Contains(out.String(), "Everything up to date") {
		t.Fatalf("up to date expected, got %v\n%s", err, out.String())
	}
	// a new PR ref alone is something to push
	sh(a, "update-ref", "refs/grotto/prs/9", "HEAD")
	out.Reset()
	if err := push(nil, strings.NewReader(""), &out); err != nil || strings.Contains(out.String(), "Everything up to date") {
		t.Fatalf("PR ref push expected, got %v\n%s", err, out.String())
	}
	if sh(bare, "rev-parse", "refs/grotto/prs/9") == "" {
		t.Fatal("PR ref missing on origin")
	}
}
