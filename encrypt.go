// CLAUDE DO NOT TOUCH THIS
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// grotto encrypt prepares the current repo for Grotto without pushing anything: an RSA GPG key for gcrypt,
// origin pointing at Grotto/git/<name>, and LFS routed through the crypt remote.
func encrypt(args []string, out io.Writer) error {
	top, err := git("rev-parse", "--show-toplevel")
	if err != nil {
		return errors.New("not inside a git repo, run git init first")
	}

	name := filepath.Base(top)
	if len(args) == 1 {
		name = args[0]
	}

	key, err := gpgKey(out)
	if err != nil {
		return err
	}

	url := repoURL(name)
	if cur, _ := git("config", "--get", "remote.origin.url"); cur == "" {
		if _, err := git("remote", "add", "origin", url); err != nil {
			return err
		}
	} else if cur != url {
		return fmt.Errorf("origin already points at %s, remove it or pick that name", cur)
	}

	for k, v := range map[string]string{
		"remote.origin.gcrypt-participants": key,
		"remote.origin.gcrypt-signingkey":   key,
	} {
		if _, err := git("config", k, v); err != nil {
			return err
		}
	}
	if err := lfsInit(top); err != nil {
		return err
	}

	fmt.Fprintln(out, "ready:", name, "is set up for", url)
	fmt.Fprintln(out, "nothing was pushed; push yourself with grotto push when you want")
	return nil
}

// gpgKey returns the fingerprint of the user's RSA secret key, this creates an RSA-4096 one if there is none.
func gpgKey(out io.Writer) (string, error) {
	email, err := git("config", "user.email")
	if err != nil || email == "" {
		return "", errors.New("set git config user.email first")
	}

	if fpr := rsaSecretKey(email); fpr != "" {
		return fpr, encryptSubkey(fpr, out)
	}

	user, _ := git("config", "user.name")
	fmt.Fprintln(out, "creating an RSA-4096 GPG key for", email)

	// No passphrase, to match the no prompt login, the key file is only as safe as this acc.
	cmd := exec.Command("gpg", "--batch", "--pinentry-mode", "loopback", "--passphrase", "",
		"--quick-gen-key", strings.TrimSpace(user+" <"+email+">"), "rsa4096", "default", "never")
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("gpg --quick-gen-key: %v", err)
	}
	if fpr := rsaSecretKey(email); fpr != "" {
		return fpr, encryptSubkey(fpr, out)
	}
	return "", errors.New("gpg made a key but it was not found afterwards")
}

// encryptSubkey adds an RSA-4096 encryption subkey when the key can only sign, since gcrypt must encrypt to it.
func encryptSubkey(fpr string, out io.Writer) error {
	b, err := exec.Command("gpg", "--list-secret-keys", "--with-colons", fpr).Output()
	if err != nil {
		return fmt.Errorf("gpg --list-secret-keys: %v", err)
	}
	if canEncrypt(string(b)) {
		return nil
	}
	fmt.Fprintln(out, "adding an RSA-4096 encryption subkey to", fpr)
	cmd := exec.Command("gpg", "--batch", "--pinentry-mode", "loopback", "--passphrase", "",
		"--quick-add-key", fpr, "rsa4096", "encr", "never")
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("gpg --quick-add-key: %v", err)
	}
	return nil
}

// canEncrypt reads the key's combined capabilities (field 12 of the sec line, I forget), where E means usable for encryption.
func canEncrypt(colons string) bool {
	for _, l := range strings.Split(colons, "\n") {
		if f := strings.Split(l, ":"); f[0] == "sec" && len(f) > 11 {
			return strings.Contains(f[11], "E")
		}
	}
	return false
}

// ownSigner makes a new clone accept only manifests signed by the user's own RSA key, instead of any key in the keyring
func ownSigner() []string {
	email, _ := git("config", "user.email")
	if fpr := rsaSecretKey(email); fpr != "" {
		return []string{"-c", "remote.origin.gcrypt-participants=" + fpr}
	}
	fmt.Fprintln(os.Stderr, "grotto: no RSA key for your git email, accepting any signer in your keyring")
	return nil
}

// rsaSecretKey picks the first RSA (algorithm 1) secret key for email - ECC is risky given the recent developments.
func rsaSecretKey(email string) string {
	b, err := exec.Command("gpg", "--list-secret-keys", "--with-colons", email).Output()
	if err != nil {
		return ""
	}
	return parseRSAKey(string(b))
}

func parseRSAKey(colons string) string {
	rsa := false
	for _, l := range strings.Split(colons, "\n") {
		f := strings.Split(l, ":")
		switch {
		case f[0] == "sec":
			rsa = len(f) > 3 && f[3] == "1" && f[1] != "r" && f[1] != "e"
		case f[0] == "fpr" && rsa && len(f) > 9:
			return f[9]
		}
	}
	return ""
}
