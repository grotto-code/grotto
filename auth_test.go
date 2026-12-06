package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Seal a config to the TPM and open it into the runtime dir, as the login service does
func TestSealAndUnlock(t *testing.T) {
	probe := exec.Command("systemd-creds", "--user", "--with-key=tpm2+host", "--name="+credName, "encrypt", "-", filepath.Join(t.TempDir(), "p"))
	probe.Stdin = bytes.NewReader([]byte("x"))
	if probe.Run() != nil {
		t.Skip("no user-scoped TPM credentials here")
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	conf := []byte("[gdrive]\ntype = drive\n")
	if err := seal(conf, sealedPath()); err != nil {
		t.Fatal(err)
	}
	if sealed, _ := os.ReadFile(sealedPath()); bytes.Contains(sealed, []byte("gdrive")) {
		t.Fatal("sealed file holds plaintext")
	}
	if err := authUnlock(); err != nil {
		t.Fatal(err)
	}
	dst, _ := runtimePath()
	got, _ := os.ReadFile(dst)
	st, _ := os.Stat(dst)
	if !bytes.Equal(got, conf) || st.Mode().Perm() != 0o600 {
		t.Fatalf("opened config %q mode %v", got, st.Mode())
	}
}
