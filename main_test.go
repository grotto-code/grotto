package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Two clones (A, B) of one local bare repo, driven through run().
// Uses the machine's git identity: a local commit guard forbids other names.
func TestTwoClones(t *testing.T) {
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
	grotto := func(dir string, args ...string) string {
		t.Helper()
		t.Chdir(dir)
		var out bytes.Buffer
		if err := run(args, &out); err != nil {
			t.Fatalf("grotto %v: %v", args, err)
		}
		return out.String()
	}
	want := func(got, sub string) {
		t.Helper()
		if !strings.Contains(got, sub) {
			t.Fatalf("want %q in:\n%s", sub, got)
		}
	}
	commit := func(dir, file string) {
		t.Helper()
		os.WriteFile(filepath.Join(dir, file), []byte(file), 0o644)
		sh(dir, "add", file)
		sh(dir, "commit", "-qm", "add "+file)
	}

	sh(root, "init", "-q", "--bare", "-b", "main", bare)
	sh(root, "init", "-q", "-b", "main", a)
	commit(a, "README")
	sh(a, "remote", "add", "origin", bare)
	sh(a, "push", "-q", "origin", "main")
	sh(a, "branch", "--set-upstream-to=origin/main")

	// A: feature branch + PR #1 with a comment, then sync.
	sh(a, "checkout", "-qb", "feat")
	commit(a, "feat.txt")
	sh(a, "checkout", "-q", "main")
	want(grotto(a, "pr", "create", "--base", "main", "--head", "feat", "--title", "Add feat", "--body", "why"), "#1")
	grotto(a, "pr", "comment", "1", "-m", "first look")
	want(grotto(a, "pr", "list"), "#1\topen\tAdd feat")
	grotto(a, "sync")

	// B: clone (via grotto clone with a plain URL), sees PR #1.
	grotto(root, "clone", "file://"+bare, "b")
	v := grotto(b, "pr", "view", "1")
	want(v, "Add feat [open]")
	want(v, "first look")

	// Both comment offline; syncs must replay, not lose, events.
	grotto(b, "pr", "comment", "1", "-m", "from bob")
	grotto(b, "sync")
	grotto(a, "pr", "comment", "1", "-m", "from alice")
	grotto(a, "sync")
	v = grotto(a, "pr", "view", "1")
	want(v, "from bob")
	want(v, "from alice")

	// A merges; B fast-forwards main and sees the merged state.
	want(grotto(a, "pr", "merge", "1"), "merged #1 into main")
	if _, err := os.Stat(filepath.Join(a, "feat.txt")); err != nil {
		t.Fatal("feat.txt not merged into main")
	}
	grotto(a, "sync")
	grotto(b, "sync")
	want(grotto(b, "pr", "list", "--state", "merged"), "#1\tmerged")
	want(sh(b, "log", "-1", "--format=%s", "main"), "Merge PR #1: Add feat")
	if _, err := os.Stat(filepath.Join(b, "feat.txt")); err != nil {
		t.Fatal("B main not fast-forwarded")
	}

	// Id clash: both create #2 offline; B's moves to #3 on sync.
	want(grotto(a, "pr", "create", "--base", "main", "--head", "feat", "--title", "From A"), "#2")
	sh(b, "checkout", "-qb", "fix")
	sh(b, "checkout", "-q", "main")
	want(grotto(b, "pr", "create", "--base", "main", "--head", "fix", "--title", "From B"), "#2")
	grotto(a, "sync")
	want(grotto(b, "sync"), "your #2 is now #3")
	grotto(b, "pr", "close", "3")
	grotto(b, "sync")
	grotto(a, "sync")
	l := grotto(a, "pr", "list", "--state", "all")
	want(l, "#2\topen\tFrom A")
	want(l, "#3\tclosed\tFrom B")
	if grotto(a, "pr", "list", "--state", "closed") != "#3\tclosed\tFrom B\tmain <- fix\n" {
		t.Fatal("closed filter wrong")
	}

	// Closed PRs can't be merged; activity feed has events and branch tips.
	t.Chdir(a)
	if err := run([]string{"pr", "merge", "3"}, &bytes.Buffer{}); err == nil {
		t.Fatal("merged a closed PR")
	}
	lg := grotto(a, "log")
	want(lg, "> merge PR #1")
	want(lg, "> close PR #3")
	want(lg, "branch main @")
}

func TestRepoURL(t *testing.T) {
	t.Setenv("GROTTO_REMOTE", "")
	for in, out := range map[string]string{
		"notes":                  "grotto::gdrive:Grotto/git/notes",
		"gcrypt::rclone://x:y/z": "gcrypt::rclone://x:y/z",
		"file:///tmp/a.git":      "file:///tmp/a.git",
	} {
		if got := repoURL(in); got != out {
			t.Errorf("repoURL(%q) = %q, want %q", in, got, out)
		}
	}
	t.Setenv("GROTTO_REMOTE", "drive2")
	if got := repoURL("n"); got != "grotto::drive2:Grotto/git/n" {
		t.Errorf("GROTTO_REMOTE ignored: %q", got)
	}
}

// rclone stats become one redrawn bar ending in a newline; gcrypt's rclone warnings are dropped
func TestShowProgress(t *testing.T) {
	in := "gcrypt: WARNING: rclone support is experimental.\n" +
		"gcrypt: Setting up new repository\n" +
		"<5>NOTICE:     1.027 MiB / 2.861 MiB, 36%, 1.027 MiB/s, ETA 1s\r" +
		"<5>NOTICE:     2.861 MiB / 2.861 MiB, 100%, 1.014 MiB/s, ETA 0s\r" +
		"<5>NOTICE:           0 B / 0 B, -, 0 B/s, ETA -\r" +
		"gcrypt: Encrypting to: -r ABC\n"
	var out bytes.Buffer
	showProgress(strings.NewReader(in), &out)
	got := out.String()
	if strings.Contains(got, "experimental") {
		t.Fatalf("warning kept: %q", got)
	}
	want := "gcrypt: Setting up new repository\n\r\x1b[2K  [########----------------]  36%  1.027 MiB / 2.861 MiB  1.027 MiB/s  ETA 1s\r\x1b[2K  [########################] 100%  2.861 MiB / 2.861 MiB  1.014 MiB/s  ETA 0s\ngcrypt: Encrypting to: -r ABC\n"
	if got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

// A clone of a remote without HEAD (like gcrypt) has an empty master; checkoutDefault picks main.
func TestCheckoutDefault(t *testing.T) {
	root := t.TempDir()
	src, dst := filepath.Join(root, "src"), filepath.Join(root, "dst")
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
	sh(root, "init", "-q", "-b", "main", src)
	os.WriteFile(filepath.Join(src, "README"), []byte("hi"), 0o644)
	sh(src, "add", "README")
	sh(src, "commit", "-qm", "first")
	sh(root, "init", "-q", "-b", "master", dst)
	sh(dst, "remote", "add", "origin", src)
	sh(dst, "fetch", "-q", "origin")
	if err := checkoutDefault(dst); err != nil {
		t.Fatal(err)
	}
	if b := sh(dst, "branch", "--show-current"); b != "main" {
		t.Fatalf("on %q, want main", b)
	}
	if _, err := os.Stat(filepath.Join(dst, "README")); err != nil {
		t.Fatal("README not checked out")
	}
}
