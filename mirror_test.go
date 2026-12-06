package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMirror(t *testing.T) {
	root := t.TempDir()
	repo, gh := filepath.Join(root, "repo"), filepath.Join(root, "github.git")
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
	grotto := func(args ...string) {
		t.Helper()
		t.Chdir(repo)
		if err := run(args, &bytes.Buffer{}); err != nil {
			t.Fatalf("grotto %v: %v", args, err)
		}
	}
	sh(root, "init", "-q", "--bare", "-b", "main", gh)
	sh(root, "init", "-q", "-b", "main", repo)
	os.WriteFile(filepath.Join(repo, "README"), []byte("hi"), 0o644)
	sh(repo, "add", "README")
	sh(repo, "commit", "-qm", "add README")
	sh(repo, "checkout", "-qb", "feat")
	grotto("pr", "create", "--base", "main", "--head", "feat", "--title", "Add feat", "--body", "Why it helps")
	grotto("pr", "comment", "1", "-m", "Looks good")

	grotto("mirror", gh)
	first := sh(gh, "rev-parse", "grotto-activity")
	if sh(gh, "rev-parse", "main") != sh(repo, "rev-parse", "main") {
		t.Fatal("main not mirrored")
	}
	act := sh(gh, "show", "grotto-activity:ACTIVITY.md")
	pr := sh(gh, "show", "grotto-activity:prs/1.md")
	for _, w := range []string{"[#1 Add feat](prs/1.md) - open, feat into main", "Trigodil comment PR #1"} {
		if !strings.Contains(act, w) {
			t.Fatalf("want %q in ACTIVITY.md:\n%s", w, act)
		}
	}
	for _, w := range []string{"# Add feat (#1)", "Why it helps", "commented on", "Looks good"} {
		if !strings.Contains(pr, w) {
			t.Fatalf("want %q in prs/1.md:\n%s", w, pr)
		}
	}
	if strings.Contains(act+pr, sh(repo, "config", "user.email")) {
		t.Fatal("emails leaked into the public pages")
	}
	// the activity branch is an orphan, and an unchanged repo mirrors to the same commit
	if sh(gh, "rev-list", "--count", "grotto-activity") != "1" {
		t.Fatal("grotto-activity should have one root commit")
	}
	grotto("mirror", gh)
	if sh(gh, "rev-parse", "grotto-activity") != first {
		t.Fatal("unchanged repo made a new activity commit")
	}
	grotto("pr", "close", "1")
	grotto("mirror", gh)
	if sh(gh, "rev-list", "--count", "grotto-activity") != "2" || !strings.Contains(sh(gh, "show", "grotto-activity:prs/1.md"), "closed this") {
		t.Fatal("close not exported on top of the old activity")
	}
}

// mirroring straight from a repo URL leaves no clone behind and still exports the PRs
func TestMirrorFrom(t *testing.T) {
	root := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(root, "run"))
	src, dst, work := filepath.Join(root, "src.git"), filepath.Join(root, "dst.git"), filepath.Join(root, "work")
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
	sh(root, "init", "-q", "--bare", "-b", "main", src)
	sh(root, "init", "-q", "--bare", "-b", "main", dst)
	sh(root, "init", "-q", "-b", "main", work)
	os.WriteFile(filepath.Join(work, "README"), []byte("hi"), 0o644)
	sh(work, "add", "README")
	sh(work, "commit", "-qm", "add README")
	t.Chdir(work)
	if err := run([]string{"pr", "create", "--base", "main", "--head", "main", "--title", "Kept"}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	sh(work, "push", "-q", src, "main", "refs/grotto/*:refs/grotto/*")
	t.Chdir(root)
	if err := run([]string{"mirror", "--repo", "file://" + src, dst}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if sh(dst, "rev-parse", "main") != sh(work, "rev-parse", "main") || !strings.Contains(sh(dst, "show", "grotto-activity:prs/1.md"), "Kept") {
		t.Fatal("mirror from repo URL missed main or the PR")
	}
	if left, _ := os.ReadDir(filepath.Join(root, "run", "grotto")); len(left) != 0 {
		t.Fatalf("temp clone left behind: %v", left)
	}
}
