// Your code formatting is unreadable, clean it up claude.

package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// put, ls and get wrap rclone on the crypt remote; files live under Files/ so they never mix with LFS objects

func cryptRemote() (string, error) {
	r := os.Getenv("GROTTO_LFS_REMOTE")
	if r == "" {
		return "", errors.New("GROTTO_LFS_REMOTE is unset, run source ~/.bashrc or grotto auth setup")
	}

	// Refuse anything but a crypt remote, so a typo can never upload plaintext
	conf, err := rclone("config", "show", r)
	if err != nil {
		return "", err
	}

	for _, l := range strings.Split(conf, "\n") {
		if k, v, ok := strings.Cut(l, "="); ok && strings.TrimSpace(k) == "type" && strings.TrimSpace(v) == "crypt" {
			return r, nil
		}
	}

	return "", fmt.Errorf("%s is not an rclone crypt remote, refusing to upload plaintext", r)
}

func filesPath(remote, name string) string {
	name = strings.Trim(name, "/")
	if name == "." {
		name = ""
	}

	return remote + ":Files/" + name
}

func put(args []string, in io.Reader, out io.Writer) error {
	args, flag := takeFlags(args, map[string]string{"--rename": "r", "--overwrite": "o", "--skip": "s"})
	if len(args) < 1 || len(args) > 2 {
		return errors.New("usage: grotto put <file or folder> [name] [--rename|--overwrite|--skip]")
	}

	remote, err := cryptRemote()
	if err != nil {
		return err
	}

	src := strings.TrimRight(args[0], "/")
	st, err := os.Stat(src)
	if err != nil {
		return err
	}

	name := filepath.Base(src)
	if len(args) == 2 {
		name = args[1]
	}

	taken, err := filesIn(remote, filepath.Dir(name))
	if err != nil {
		return err
	}

	if taken[filepath.Base(name)] {
		q := name + " is already in Files. [r]ename, [o]verwrite or [s]kip? "
		switch choose(bufio.NewReader(in), out, flag, q, "ros") {
		case "r":
			name = freeName(name, taken)
		case "o":
		default:
			fmt.Fprintln(out, "skipped:", name)
			return nil
		}
	}

	dst := filesPath(remote, name)
	copyCmd := "copy"
	if !st.IsDir() {
		copyCmd = "copyto"
	}

	if err := rcloneLoud(copyCmd, src, dst, "--progress"); err != nil {
		return err
	}

	checkSrc, checkDst := src, dst
	if !st.IsDir() {
		checkSrc, checkDst = filepath.Dir(src), filesPath(remote, filepath.Dir(name))
	}

	check := []string{"check", checkSrc, checkDst, "--one-way", "--download"}
	if !st.IsDir() {
		check = append(check, "--include", "/"+filepath.Base(src))
	}

	if err := rcloneLoud(check...); err != nil {
		return fmt.Errorf("uploaded, but the encrypted copy did not verify: %v", err)
	}

	fmt.Fprintln(out, "encrypted and verified:", name)
	return nil
}

func ls(args []string, out io.Writer) error {
	remote, err := cryptRemote()
	if err != nil {
		return err
	}

	if len(args) == 1 && args[0] == "--google" {
		under, err := underlying(remote)
		if err != nil {
			return err
		}
		listing, err := rclone("lsf", "-R", "--max-depth", "3", under)
		fmt.Fprintln(out, listing)
		return err
	}

	path := ""
	if len(args) == 1 {
		path = args[0]
	}

	listing, err := rclone("lsf", filesPath(remote, path))
	// rclone exits 3 when the folder does not exist yet
	if err != nil && strings.Contains(err.Error(), "exit status 3") && path == "" {
		listing, err = "(empty)", nil
	}

	if err != nil {
		return err
	}

	fmt.Fprintln(out, listing)
	return nil
}

// underlying is the Drive folder behind the crypt remote, which is what Google stores
func underlying(remote string) (string, error) {
	conf, err := rclone("config", "show", remote)
	if err != nil {
		return "", err
	}

	for _, l := range strings.Split(conf, "\n") {
		if k, v, ok := strings.Cut(l, "="); ok && strings.TrimSpace(k) == "remote" {
			return strings.TrimSpace(v), nil
		}
	}

	return "", fmt.Errorf("%s has no underlying remote", remote)
}

func get(args []string, out io.Writer) error {
	if len(args) < 1 || len(args) > 2 {
		return errors.New("usage: grotto get <name> [dir]")
	}

	remote, err := cryptRemote()
	if err != nil {
		return err
	}

	name := strings.Trim(args[0], "/")
	dir := "."
	if len(args) == 2 {
		dir = args[1]
	}

	dst := filepath.Join(dir, filepath.Base(name))
	parent := filesPath(remote, filepath.Dir(name))
	dirs, err := rclone("lsf", "--dirs-only", parent)
	if err != nil {
		return err
	}

	copyCmd := "copyto"
	for _, d := range strings.Split(dirs, "\n") {
		if d == filepath.Base(name)+"/" {
			copyCmd = "copy"
		}
	}

	if err := rcloneLoud(copyCmd, filesPath(remote, name), dst, "--progress"); err != nil {
		return err
	}

	fmt.Fprintln(out, "decrypted into", dst)
	return nil
}
