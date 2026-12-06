package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// The rclone config (Drive token and crypt secrets) is sealed to this PC's TPM and only ever
// opened into $XDG_RUNTIME_DIR, which is RAM and is cleared at logout.

const credName = "grotto-rclone"

func sealedPath() string {
	dir, _ := os.UserConfigDir()
	return filepath.Join(dir, "grotto", "rclone.conf.cred")
}

func plainPath() string {
	dir, _ := os.UserConfigDir()
	return filepath.Join(dir, "rclone", "rclone.conf")
}

func runtimePath() (string, error) {
	run := os.Getenv("XDG_RUNTIME_DIR")
	if run == "" {
		return "", errors.New("XDG_RUNTIME_DIR is unset, log in through a systemd session")
	}
	return filepath.Join(run, "grotto", "rclone.conf"), nil
}

func auth(args []string, in io.Reader, out io.Writer) error {
	sub := ""
	if len(args) > 0 {
		sub = args[0]
	}
	switch sub {
	case "setup":
		return authSetup(in, out)
	case "unlock":
		return authUnlock()
	case "status":
		return authStatus(out)
	case "lock":
		return authLock(out)
	case "logout":
		return authLogout(out)
	}
	return errors.New("usage: grotto auth setup|unlock|lock|logout|status")
}

func seal(data []byte, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	cmd := exec.Command("systemd-creds", "--user", "--with-key=tpm2+host", "--name="+credName, "encrypt", "-", dst)
	cmd.Stdin, cmd.Stderr = bytes.NewReader(data), os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("systemd-creds encrypt: %v", err)
	}
	return nil
}

func unseal(src string) ([]byte, error) {
	cmd := exec.Command("systemd-creds", "--user", "--name="+credName, "decrypt", src, "-")
	cmd.Stderr = os.Stderr
	b, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("systemd-creds decrypt: %v", err)
	}
	return b, nil
}

// authUnlock opens the sealed config into RAM; the login service runs it, so there is no prompt
func authUnlock() error {
	dst, err := runtimePath()
	if err != nil {
		return err
	}
	data, err := unseal(sealedPath())
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o600)
}

// authLock drops the opened copy; the next login or grotto auth unlock opens it again
func authLock(out io.Writer) error {
	dst, err := runtimePath()
	if err != nil {
		return err
	}
	if err := os.Remove(dst); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	fmt.Fprintln(out, "locked until the next login or grotto auth unlock")
	return nil
}

// authLogout removes this PC's access; grotto auth setup then needs the Drive sign-in and the Bitwarden secrets
func authLogout(out io.Writer) error {
	if err := authLock(out); err != nil {
		return err
	}
	if err := os.Remove(sealedPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	exec.Command("systemctl", "--user", "disable", "grotto-unlock.service").Run()
	fmt.Fprintln(out, "logged out: run grotto auth setup to sign in again")
	return nil
}

func authStatus(out io.Writer) error {
	dst, _ := runtimePath()
	_, sealedErr := os.Stat(sealedPath())
	_, openErr := os.Stat(dst)
	_, plainErr := os.Stat(plainPath())
	fmt.Fprintln(out, "sealed to TPM:", sealedErr == nil, sealedPath())
	fmt.Fprintln(out, "open for this login:", openErr == nil, dst)
	fmt.Fprintln(out, "RCLONE_CONFIG points there:", os.Getenv("RCLONE_CONFIG") == dst)
	if plainErr == nil {
		fmt.Fprintln(out, "plaintext config still on disk:", plainPath())
	}
	return nil
}

func authSetup(in io.Reader, out io.Writer) error {
	data, err := os.ReadFile(plainPath())
	if errors.Is(err, os.ErrNotExist) {
		if data, err = newDeviceConfig(in, out); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if err := seal(data, sealedPath()); err != nil {
		return err
	}
	back, err := unseal(sealedPath())
	if err != nil || !bytes.Equal(back, data) {
		return fmt.Errorf("sealed config did not read back, nothing else changed: %v", err)
	}
	if err := authUnlock(); err != nil {
		return err
	}
	if err := installLoginUnlock(); err != nil {
		return err
	}
	fmt.Fprintln(out, "sealed the rclone config to this PC's TPM")
	if _, err := os.Stat(plainPath()); err == nil {
		fmt.Fprintln(out, "the plaintext copy is still at", plainPath(), "- delete it once the crypt secrets are in Bitwarden")
	}
	return nil
}

// newDeviceConfig signs in to Drive and rebuilds grotto-crypt from the secrets kept in Bitwarden
func newDeviceConfig(in io.Reader, out io.Writer) ([]byte, error) {
	dst, err := runtimePath()
	if err != nil {
		return nil, err
	}
	os.MkdirAll(filepath.Dir(dst), 0o700)
	os.Setenv("RCLONE_CONFIG", dst)
	fmt.Fprintln(out, "new PC: a browser opens for the Google Drive sign-in")
	if err := rcloneLoud("config", "create", "gdrive", "drive", "scope=drive"); err != nil {
		return nil, err
	}
	r := bufio.NewReader(in)
	pass := askSecret(r, out, "crypt password from Bitwarden: ")
	salt := askSecret(r, out, "crypt salt (password2) from Bitwarden: ")
	if pass == "" || salt == "" {
		return nil, errors.New("both crypt secrets are needed")
	}
	// The secrets go through stdin, so they never show up in a process list
	section := "\n[grotto-crypt]\ntype = crypt\nremote = gdrive:Grotto/LFS\nfilename_encryption = standard\ndirectory_name_encryption = true\n"
	for _, kv := range [][2]string{{"password", pass}, {"password2", salt}} {
		obscured, err := obscure(kv[1])
		if err != nil {
			return nil, err
		}
		section += kv[0] + " = " + obscured + "\n"
	}
	f, err := os.OpenFile(dst, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	_, err = f.WriteString(section)
	f.Close()
	if err != nil {
		return nil, err
	}
	return os.ReadFile(dst)
}

func obscure(secret string) (string, error) {
	cmd := exec.Command("rclone", "obscure", "-")
	cmd.Stdin, cmd.Stderr = strings.NewReader(secret), os.Stderr
	b, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("rclone obscure: %v", err)
	}
	return strings.TrimSpace(string(b)), nil
}

// askSecret reads one line with terminal echo off
func askSecret(r *bufio.Reader, out io.Writer, prompt string) string {
	fmt.Fprint(out, prompt)
	stty := func(arg string) {
		cmd := exec.Command("stty", arg)
		cmd.Stdin = os.Stdin
		cmd.Run()
	}
	stty("-echo")
	line, _ := r.ReadString('\n')
	stty("echo")
	fmt.Fprintln(out)
	return strings.TrimSpace(line)
}

// installLoginUnlock adds a systemd user service that runs grotto auth unlock at login
// and points every shell's rclone at the opened config.
func installLoginUnlock() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cfg, _ := os.UserConfigDir()
	unit := filepath.Join(cfg, "systemd", "user", "grotto-unlock.service")
	body := "[Unit]\nDescription=Open the Grotto rclone config sealed to the TPM\n\n" +
		"[Service]\nType=oneshot\nExecStart=" + exe + " auth unlock\n\n[Install]\nWantedBy=default.target\n"
	if err := os.MkdirAll(filepath.Dir(unit), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(unit, []byte(body), 0o644); err != nil {
		return err
	}
	if out, err := exec.Command("systemctl", "--user", "enable", "grotto-unlock.service").CombinedOutput(); err != nil {
		return fmt.Errorf("systemctl --user enable: %v: %s", err, out)
	}
	home, _ := os.UserHomeDir()
	rc := filepath.Join(home, ".bashrc")
	line := `export RCLONE_CONFIG="$XDG_RUNTIME_DIR/grotto/rclone.conf"`
	if b, _ := os.ReadFile(rc); !strings.Contains(string(b), line) {
		f, err := os.OpenFile(rc, os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		defer f.Close()
		fmt.Fprintln(f, line)
	}
	return nil
}
