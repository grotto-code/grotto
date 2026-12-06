package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestParseCryptSection(t *testing.T) {
	conf := `
[gdrive]
type = drive

[grotto-crypt]
type = crypt
password = obs-pass
password2 = obs-salt
`
	p, s := parseCryptSection(conf, "grotto-crypt")
	if p != "obs-pass" || s != "obs-salt" {
		t.Fatalf("got (%q, %q)", p, s)
	}
}

func TestEncryptPairPayload(t *testing.T) {
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	plain := []byte(`{"p":"pw","s":"sl","g":"key"}`)
	blob, err := encryptPairPayload(key, plain)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := aes.NewCipher(key)
	gcm, _ := cipher.NewGCM(block)
	ns := gcm.NonceSize()
	got, err := gcm.Open(nil, blob[:ns], blob[ns:], nil)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(plain) {
		t.Fatalf("got %q, want %q", got, plain)
	}
}

func TestQREncode(t *testing.T) {
	url := "grotto:" + strings.Repeat("A", 43)
	grid, err := qrEncode([]byte(url))
	if err != nil {
		t.Fatal(err)
	}
	if len(grid) != 29 || len(grid[0]) != 29 {
		t.Fatalf("expected 29x29 (version 3), got %dx%d", len(grid), len(grid[0]))
	}
	// Top-left finder center (3,3) and dark module (n-8, 8)
	if !grid[3][3] || !grid[len(grid)-8][8] {
		t.Fatal("finder or dark module missing")
	}
}

func TestWorkingSpinsThenReportsDone(t *testing.T) {
	var out bytes.Buffer
	want := errors.New("boom")
	err := working(&out, "Working, uploading", func() error { time.Sleep(400 * time.Millisecond); return want })
	if err != want || !strings.Contains(out.String(), "| Working, uploading (0s)") || !strings.Contains(out.String(), "Working, uploading, done in") {
		t.Fatalf("%v\n%q", err, out.String())
	}
}
