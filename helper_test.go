package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// the test binary doubles as git-remote-grotto when git runs it through the symlink
func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == "git-remote-grotto" {
		if err := remoteHelper(os.Args[1:], os.Stdin, os.Stdout); err != nil {
			os.Stderr.WriteString("grotto: " + err.Error() + "\n")
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// gcrypt and git-remote-grotto must read each other's repos both ways, and a repo the helper creates
func TestHelperInterop(t *testing.T) {
	if _, err := exec.LookPath("git-remote-gcrypt"); err != nil {
		t.Skip("git-remote-gcrypt not installed")
	}
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	os.Mkdir(bin, 0o755)
	self, _ := os.Executable()
	os.Symlink(self, filepath.Join(bin, "git-remote-grotto"))
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	home := filepath.Join(root, "gnupg")
	os.Mkdir(home, 0o700)
	t.Setenv("GNUPGHOME", home)
	run := func(dir string, name string, args ...string) string {
		t.Helper()
		cmd := exec.Command(name, args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v: %v\n%s", name, args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	sh := func(dir string, args ...string) string { t.Helper(); return run(dir, "git", args...) }
	run(root, "gpg", "--batch", "--passphrase", "", "--quick-gen-key", "Grotto Test <test@grotto.invalid>", "rsa2048", "default", "never")
	fpr := ""
	for _, l := range strings.Split(run(root, "gpg", "--with-colons", "--fingerprint", "-k"), "\n") {
		if f := strings.Split(l, ":"); f[0] == "fpr" && fpr == "" {
			fpr = f[9]
		}
	}
	run(root, "gpg", "--batch", "--passphrase", "", "--quick-add-key", fpr, "rsa2048", "encr", "never")
	store, fresh := filepath.Join(root, "store"), filepath.Join(root, "fresh")
	repo := func(name, remote, url string) string {
		t.Helper()
		dir := filepath.Join(root, name)
		sh(root, "init", "-q", "-b", "main", dir)
		sh(dir, "remote", "add", remote, url)
		sh(dir, "config", "remote."+remote+".gcrypt-participants", fpr)
		sh(dir, "config", "remote."+remote+".gcrypt-signingkey", fpr)
		return dir
	}
	commit := func(dir, file string) string {
		t.Helper()
		os.WriteFile(filepath.Join(dir, file), []byte(file), 0o644)
		sh(dir, "add", file)
		sh(dir, "commit", "-qm", "add "+file)
		return sh(dir, "rev-parse", "HEAD")
	}
	follow := func(dir, ref string) {
		t.Helper()
		sh(dir, "update-ref", "refs/heads/main", ref)
		sh(dir, "reset", "-q", "--hard")
	}

	a := repo("a", "g", "gcrypt::"+store)
	c1 := commit(a, "one")
	sh(a, "push", "-q", "g", "main")

	b := repo("b", "o", "grotto::"+store)
	sh(b, "fetch", "-q", "o")
	if got := sh(b, "rev-parse", "o/main"); got != c1 {
		t.Fatalf("helper fetch of a gcrypt push: got %s want %s", got, c1)
	}
	follow(b, c1)
	c2 := commit(b, "two")
	sh(b, "push", "-q", "o", "main")

	sh(a, "fetch", "-q", "g")
	if got := sh(a, "rev-parse", "g/main"); got != c2 {
		t.Fatalf("gcrypt fetch of a helper push: got %s want %s", got, c2)
	}
	follow(a, c2)
	c3 := commit(a, "three")
	sh(a, "push", "-q", "g", "main")
	sh(b, "fetch", "-q", "o")
	if got := sh(b, "rev-parse", "o/main"); got != c3 {
		t.Fatalf("helper fetch after more gcrypt pushes: got %s want %s", got, c3)
	}
	// a push with no new objects only rewrites the manifest
	sh(b, "push", "-q", "o", "o/main:refs/heads/copy")
	if !strings.Contains(sh(a, "ls-remote", "g"), "refs/heads/copy") {
		t.Fatal("ref-only push not visible to gcrypt")
	}

	// a repo the helper creates must clone with plain gcrypt
	n := repo("n", "o", "grotto::"+fresh)
	c4 := commit(n, "new")
	sh(n, "push", "-q", "o", "main")
	sh(root, "clone", "-q", "-c", "remote.origin.gcrypt-participants="+fpr, "gcrypt::"+fresh, filepath.Join(root, "clone"))
	if got := sh(filepath.Join(root, "clone"), "rev-parse", "origin/main"); got != c4 {
		t.Fatalf("gcrypt clone of a helper-made repo: got %s want %s", got, c4)
	}
}
