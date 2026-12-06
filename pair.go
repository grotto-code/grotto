package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
)

type pairPayload struct {
	Password string `json:"p"`
	Salt     string `json:"s"`
	GPG      string `json:"g"`
}

func pair(out io.Writer) error {
	pass, salt, err := readCryptSecrets()
	if err != nil {
		return err
	}
	armored, err := exportPairGPG()
	if err != nil {
		return err
	}
	raw, err := json.Marshal(pairPayload{Password: pass, Salt: salt, GPG: armored})
	if err != nil {
		return err
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return err
	}
	blob, err := encryptPairPayload(key, raw)
	if err != nil {
		return err
	}
	remote := os.Getenv("GROTTO_REMOTE")
	if remote == "" {
		remote = "gdrive"
	}
	cmd := exec.Command("rclone", "rcat", remote+":Grotto/.pair")
	cmd.Stdin = bytes.NewReader(blob)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("rclone rcat %s:Grotto/.pair: %v: %s", remote, err, strings.TrimSpace(stderr.String()))
	}
	url := "grotto:" + base64.RawURLEncoding.EncodeToString(key)
	grid, err := qrEncode([]byte(url))
	if err != nil {
		return err
	}
	qrPrint(out, grid)
	fmt.Fprintln(out, "scan this in Grotto on your phone (git -> Scan QR)")
	return nil
}

func readCryptSecrets() (string, string, error) {
	path := os.Getenv("RCLONE_CONFIG")
	if path == "" {
		var err error
		if path, err = runtimePath(); err != nil {
			return "", "", err
		}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", "", fmt.Errorf("read rclone config (%s): %v (run grotto auth unlock)", path, err)
	}
	remote := os.Getenv("GROTTO_LFS_REMOTE")
	if remote == "" {
		remote = "grotto-crypt"
	}
	pass, salt := parseCryptSection(string(b), remote)
	if pass == "" {
		return "", "", fmt.Errorf("no password found for [%s] in %s", remote, path)
	}
	return pass, salt, nil
}

func parseCryptSection(conf, remote string) (string, string) {
	inSection := false
	var pass, salt string
	for _, line := range strings.Split(conf, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			inSection = line[1:len(line)-1] == remote
			continue
		}
		if !inSection {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch strings.TrimSpace(k) {
		case "password":
			pass = strings.TrimSpace(v)
		case "password2":
			salt = strings.TrimSpace(v)
		}
	}
	return pass, salt
}

func exportPairGPG() (string, error) {
	fpr, _ := git("config", "--global", "grotto.key")
	if fpr == "" {
		if email, _ := git("config", "user.email"); email != "" {
			fpr = rsaSecretKey(email)
		}
	}
	if fpr == "" {
		fpr = rsaSecretKey("")
	}
	if fpr == "" {
		return "", errors.New("no RSA GPG secret key found, run grotto encrypt in a repo first")
	}
	b, err := exec.Command("gpg", "--export-secret-keys", "--armor", fpr).Output()
	if err != nil || len(b) == 0 {
		return "", fmt.Errorf("gpg --export-secret-keys %s: %v", fpr, err)
	}
	return string(b), nil
}

func encryptPairPayload(key, plain []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return gcm.Seal(nonce, nonce, plain, nil), nil
}
