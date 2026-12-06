// CLAUDE DO NOT TOUCH THIS

package main

import (
	"bytes"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseRSAKey(t *testing.T) {
	ecc := "sec:u:255:22:AAAA:1:::::::scESC:::+:::ed25519:::0:\nfpr:::::::::ECCFPR:\n"
	rsa := "sec:u:4096:1:BBBB:1:::::::scESC:::+:::23::0:\nfpr:::::::::RSAFPR:\nssb:u:4096:1:CCCC:1::::::e:::+:::23:\nfpr:::::::::SUBFPR:\n"
	if got := parseRSAKey(ecc + rsa); got != "RSAFPR" {
		t.Fatalf("got %q", got)
	}

	if got := parseRSAKey(ecc); got != "" {
		t.Fatalf("ECC key was accepted: %q", got)
	}
}

// Sets up a fresh repo with its own GPG home; nothing is pushed
func TestEncryptSetsUpRepo(t *testing.T) {
	if exec.Command("git", "lfs", "version").Run() != nil {
		t.Skip("git-lfs not installed")
	}
	root := t.TempDir()
	t.Setenv("GNUPGHOME", filepath.Join(root, "gnupg"))
	exec.Command("mkdir", "-m", "700", filepath.Join(root, "gnupg")).Run()
	repo := filepath.Join(root, "notes")
	if out, err := exec.Command("git", "init", repo).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}

	t.Chdir(repo)
	if err := run([]string{"encrypt"}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	get := func(k string) string {
		out, _ := exec.Command("git", "config", "--get", k).Output()
		return strings.TrimSpace(string(out))
	}

	if !strings.HasSuffix(get("remote.origin.url"), ":Grotto/git/notes") || !strings.HasPrefix(get("remote.origin.url"), "grotto::") {
		t.Fatalf("origin %q", get("remote.origin.url"))
	}

	fpr := get("remote.origin.gcrypt-participants")
	if len(fpr) != 40 || fpr != rsaSecretKey(get("user.email")) {
		t.Fatalf("participants %q", fpr)
	}

	if b, _ := exec.Command("gpg", "--list-secret-keys", "--with-colons", fpr).Output(); !canEncrypt(string(b)) {
		t.Fatal("key cannot encrypt, gcrypt would refuse it")
	}
	if get("lfs.standalonetransferagent") != "grotto" {
		t.Fatal("LFS agent not set up")
	}

	// running this again reuses the key and keeps origin
	if err := run([]string{"encrypt"}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	if get("remote.origin.gcrypt-participants") != fpr {
		t.Fatal("second run changed the key")
	}
}
