package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeFilesRclone maps "remote:path" to $FAKE_RCLONE_ROOT/remote/path and copies plainly
const fakeFilesRclone = `#!/bin/sh
map() { case "$1" in *:*) echo "$FAKE_RCLONE_ROOT/${1%%:*}/${1#*:}";; *) echo "$1";; esac; }
case "$1" in
copy) mkdir -p "$(map "$3")" && cp -r "$(map "$2")/." "$(map "$3")";;
copyto) mkdir -p "$(dirname "$(map "$3")")" && cp "$(map "$2")" "$(map "$3")";;
check) exit 0;;
lsf) if [ "$2" = "--dirs-only" ]; then d=$(map "$3"); for f in "$d"/*; do [ -d "$f" ] && echo "$(basename "$f")/"; done; true; else d=$(map "$2"); for f in "$d"/*; do [ -d "$f" ] && echo "$(basename "$f")/" || echo "$(basename "$f")"; done; fi;;
config) echo "[x]"; echo "type = ${FAKE_RCLONE_TYPE:-crypt}";;
*) exit 1;;
esac
`

func TestPutLsGet(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	os.MkdirAll(bin, 0o755)
	os.WriteFile(filepath.Join(bin, "rclone"), []byte(fakeFilesRclone), 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_RCLONE_ROOT", filepath.Join(root, "store"))
	t.Setenv("GROTTO_LFS_REMOTE", "crypt")

	src := filepath.Join(root, "Notes")
	os.MkdirAll(filepath.Join(src, "sub"), 0o755)
	os.WriteFile(filepath.Join(src, "sub", "a.txt"), []byte("hi"), 0o644)
	single := filepath.Join(root, "one.pdf")
	os.WriteFile(single, []byte("pdf"), 0o644)

	grotto := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		if err := run(args, &out); err != nil {
			t.Fatalf("grotto %v: %v", args, err)
		}
		return out.String()
	}
	grotto("put", src)
	grotto("put", single)
	if got := grotto("ls"); !strings.Contains(got, "Notes/") || !strings.Contains(got, "one.pdf") {
		t.Fatalf("ls: %q", got)
	}
	back := filepath.Join(root, "back")
	os.MkdirAll(back, 0o755)
	grotto("get", "Notes", back)
	grotto("get", "one.pdf", back)
	if b, _ := os.ReadFile(filepath.Join(back, "Notes", "sub", "a.txt")); string(b) != "hi" {
		t.Fatalf("folder came back as %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(back, "one.pdf")); string(b) != "pdf" {
		t.Fatalf("file came back as %q", b)
	}
}

// A plain remote must be refused before anything is sent
func TestPutRefusesPlainRemote(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	os.MkdirAll(bin, 0o755)
	os.WriteFile(filepath.Join(bin, "rclone"), []byte(fakeFilesRclone), 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_RCLONE_ROOT", filepath.Join(root, "store"))
	t.Setenv("FAKE_RCLONE_TYPE", "drive")
	t.Setenv("GROTTO_LFS_REMOTE", "gdrive")
	f := filepath.Join(root, "secret.txt")
	os.WriteFile(f, []byte("x"), 0o644)
	err := run([]string{"put", f}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "not an rclone crypt remote") {
		t.Fatalf("want refusal, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "store")); !os.IsNotExist(err) {
		t.Fatal("something was uploaded")
	}
}
