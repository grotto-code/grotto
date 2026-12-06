package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// migrate copies My Drive (minus Grotto/ and Google Docs) into a vault mounted by desktop Cryptomator,
// checks every copy byte for byte, then moves only the matching originals to Drive trash.
func migrate(args []string, in io.Reader, out io.Writer) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: grotto migrate <mounted vault dir> [--yes]")
	}
	vault, yes := args[0], len(args) > 1 && args[1] == "--yes"
	if st, err := os.Stat(vault); err != nil || !st.IsDir() {
		return fmt.Errorf("%s is not a folder, unlock the vault in Cryptomator and pass its mount point", vault)
	}
	src := strings.TrimSuffix(base(), "Grotto/git")
	dst := filepath.Join(vault, "From Drive")
	filters := []string{"--exclude", "/Grotto/**", "--drive-skip-gdocs"}

	listing, err := rclone(append([]string{"lsf", "-R", "--files-only", src}, filters...)...)
	if err != nil {
		return err
	}
	dupes := duplicates(strings.Split(listing, "\n"))

	fmt.Fprintln(out, "copying Drive into", dst)
	if err := rcloneLoud(append([]string{"copy", src, dst, "--progress"}, filters...)...); err != nil {
		return err
	}

	tmp, err := os.MkdirTemp("", "grotto-migrate-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	match := filepath.Join(tmp, "match.txt")
	// check exits non-zero when some files differ; those are simply not in the match list
	if err := rcloneLoud(append([]string{"check", src, dst, "--one-way", "--download", "--match", match}, filters...)...); err != nil && !exitedWith(err, 1) {
		return fmt.Errorf("verifying the copy failed, nothing was trashed: %w", err)
	}
	matched, err := os.ReadFile(match)
	if err != nil {
		return fmt.Errorf("no verified list from rclone check, nothing was trashed: %w", err)
	}
	verified := trashable(strings.Split(string(matched), "\n"), dupes)

	for _, d := range sortedKeys(dupes) {
		fmt.Fprintln(out, "kept on Drive, name used twice in one folder:", d)
	}
	if len(verified) == 0 {
		fmt.Fprintln(out, "nothing verified to trash")
		return nil
	}
	fmt.Fprintf(out, "%d files verified in the vault. Move their originals to Drive trash (kept 30 days)? [y/N] ", len(verified))
	if !yes {
		answer, _ := bufio.NewReader(in).ReadString('\n')
		if strings.TrimSpace(strings.ToLower(answer)) != "y" {
			fmt.Fprintln(out, "left the originals in place")
			return nil
		}

	} else {
		fmt.Fprintln(out, "y")
	}
	list := filepath.Join(tmp, "trash.txt")
	if err := os.WriteFile(list, []byte(strings.Join(verified, "\n")+"\n"), 0o600); err != nil {
		return err
	}
	return rcloneLoud("delete", src, "--files-from-raw", list, "--drive-use-trash=true")
}

// duplicates are paths Drive holds more than once, where rclone copies only one of them
func duplicates(paths []string) map[string]bool {
	seen, dupes := map[string]bool{}, map[string]bool{}
	for _, p := range paths {
		if p == "" {
			continue
		}
		if seen[p] {
			dupes[p] = true
		}
		seen[p] = true
	}
	return dupes
}

// Genius
func trashable(matched []string, dupes map[string]bool) []string {
	var keep []string
	for _, p := range matched {
		if p != "" && !dupes[p] && !strings.HasPrefix(p, "Grotto/") {
			keep = append(keep, p)
		}
	}
	return keep
}

func sortedKeys(m map[string]bool) []string {
	var keys []string
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func rcloneLoud(args ...string) error {
	cmd := exec.Command("rclone", args...)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("rclone %s: %w", args[0], err)
	}
	return nil
}

// exitedWith reports whether a command failed with exactly this exit code
func exitedWith(err error, code int) bool {
	var ee *exec.ExitError
	return errors.As(err, &ee) && ee.ExitCode() == code
}
