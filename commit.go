package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// ~/Grotto is a plain working folder: drop files in, grotto status shows what changed,
// grotto commit encrypts and uploads the changes to Files/ and verifies them. Nothing is deleted on either side.

func grottoDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(home, "Grotto")
	return dir, os.MkdirAll(dir, 0o700)
}

func status(out io.Writer) error {
	remote, err := cryptRemote()
	if err != nil {
		return err
	}
	dir, err := grottoDir()
	if err != nil {
		return err
	}
	// a dry run lists exactly what commit would upload; rclone logs each file as JSON on stderr
	cmd := exec.Command("rclone", "copy", dir, filesPath(remote, ""), "--dry-run", "--use-json-log", "--log-level", "NOTICE")
	var logs bytes.Buffer
	cmd.Stderr = &logs
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("rclone copy --dry-run: %v: %s", err, logs.String())
	}
	changed := pendingFiles(logs.String())
	if len(changed) == 0 {
		fmt.Fprintln(out, "nothing to commit in", dir)
	}
	for _, f := range changed {
		fmt.Fprintln(out, "to commit:", f)
	}
	return nil
}

func pendingFiles(jsonLogs string) []string {
	var files []string
	for _, line := range strings.Split(jsonLogs, "\n") {
		var entry struct {
			Msg    string `json:"msg"`
			Object string `json:"object"`
		}
		if json.Unmarshal([]byte(line), &entry) == nil && entry.Object != "" && strings.Contains(entry.Msg, "--dry-run") {
			files = append(files, entry.Object)
		}
	}
	sort.Strings(files)
	return files
}

func commit(out io.Writer) error {
	remote, err := cryptRemote()
	if err != nil {
		return err
	}
	dir, err := grottoDir()
	if err != nil {
		return err
	}
	dst := filesPath(remote, "")
	if err := rcloneLoud("copy", dir, dst, "--progress"); err != nil {
		return err
	}
	if err := rcloneLoud("check", dir, dst, "--one-way", "--download"); err != nil {
		return fmt.Errorf("uploaded, but some encrypted copies did not verify, run grotto commit again: %v", err)
	}
	fmt.Fprintln(out, "committed and verified", dir)
	return nil
}
