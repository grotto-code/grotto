package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fakeRclone maps "remote:path" to $FAKE_RCLONE_ROOT/remote/path for lsf and copyto.
const fakeRclone = `#!/bin/sh
map() { case "$1" in *:*) echo "$FAKE_RCLONE_ROOT/${1%%:*}/${1#*:}";; *) echo "$1";; esac; }
case "$1" in
lsf) f=$(map "$2"); [ -e "$f" ] && basename "$f"; exit 0;;
copyto) s=$(map "$2"); d=$(map "$3"); mkdir -p "$(dirname "$d")" && cp "$s" "$d";;
config) echo "[x]"; echo "type = ${FAKE_RCLONE_TYPE:-crypt}";;
*) exit 1;;
esac
`

// Push an LFS file through the grotto agent, then clone it back with grotto clone.
func TestLFSRoundTrip(t *testing.T) {
	if exec.Command("git", "lfs", "version").Run() != nil {
		t.Skip("git-lfs not installed")
	}
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	os.MkdirAll(bin, 0o755)
	if out, err := exec.Command(filepath.Join(runtime.GOROOT(), "bin", "go"), "build", "-o", filepath.Join(bin, "grotto"), ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	os.WriteFile(filepath.Join(bin, "rclone"), []byte(fakeRclone), 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_RCLONE_ROOT", filepath.Join(root, "store"))
	t.Setenv("GROTTO_LFS_REMOTE", "crypt")

	sh := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	bare, a := filepath.Join(root, "models.git"), filepath.Join(root, "a")
	sh(root, "init", "--bare", bare)
	sh(root, "init", a)
	sh(a, "remote", "add", "origin", bare)
	if err := lfsInit(a); err != nil {
		t.Fatal(err)
	}
	sh(a, "lfs", "track", "*.safetensors")
	weights := bytes.Repeat([]byte("weights!"), 1<<17)
	os.WriteFile(filepath.Join(a, "model.safetensors"), weights, 0o644)
	sh(a, "add", ".")
	sh(a, "commit", "-m", "weights")
	sh(a, "push", "origin", "HEAD:main")
	sh(bare, "symbolic-ref", "HEAD", "refs/heads/main")

	objs, _ := filepath.Glob(filepath.Join(root, "store", "crypt", "models", "*", "*", "*"))
	if len(objs) != 1 {
		t.Fatalf("want 1 stored object, got %v", objs)
	}

	b := filepath.Join(root, "b")
	if err := run([]string{"clone", "file://" + bare, b}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(b, "model.safetensors"))
	if !bytes.Equal(got, weights) {
		t.Fatalf("clone has %d bytes, starts %q", len(got), strings.SplitN(string(got), "\n", 2)[0])
	}
}
