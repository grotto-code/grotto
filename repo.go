package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
)

// nestedRepos lists folders committed as gitlinks (they have their own .git), whose files never get pushed
func nestedRepos() []string {
	s, err := git("ls-files", "--stage")
	if err != nil {
		return nil
	}
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if meta, p, ok := strings.Cut(l, "\t"); ok && strings.HasPrefix(meta, "160000 ") {
			out = append(out, p)
		}
	}
	return out
}

func warnNested(out io.Writer) {
	for _, p := range nestedRepos() {
		fmt.Fprintf(out, "warning: %s has its own .git, so only a pointer to its commit is pushed, its files stay on this PC\n", p)
	}
}

// rcloneDirs lists the folder names directly inside remote
func rcloneDirs(remote string) (map[string]bool, error) {
	cmd := exec.Command("rclone", "lsf", "--dirs-only", remote)
	cmd.Stderr = os.Stderr
	b, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("rclone lsf %s: %v", remote, err)
	}
	dirs := map[string]bool{}
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSuffix(strings.TrimSpace(l), "/"); l != "" {
			dirs[l] = true
		}
	}
	return dirs, nil
}

func trash(target string) error {
	cmd := exec.Command("rclone", "purge", "--drive-use-trash=true", target)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("rclone purge %s: %v", target, err)
	}
	return nil
}

// repoDelete moves Grotto/git/<name> and its LFS objects to Drive trash after the user types the name
func repoDelete(name string, in io.Reader, out io.Writer) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\:`) {
		return fmt.Errorf("%q is not a repo name", name)
	}
	repos, err := rcloneDirs(base())
	if err != nil {
		return err
	}
	if !repos[name] {
		return fmt.Errorf("no repo %s in %s", name, base())
	}
	r := bufio.NewReader(in)
	if err := deleteAllowed(name, r, out); err != nil {
		return err
	}
	targets := []string{base() + "/" + name}
	if lfs := os.Getenv("GROTTO_LFS_REMOTE"); lfs != "" {
		if dirs, err := rcloneDirs(lfs + ":"); err == nil && dirs[name] {
			targets = append(targets, lfs+":"+name)
		}
	}
	fmt.Fprintf(out, "This moves %s to Drive trash.\nType %s to confirm: ", strings.Join(targets, " and "), name)
	line, _ := r.ReadString('\n')
	if strings.TrimSpace(line) != name {
		return errors.New("delete aborted")
	}
	for _, t := range targets {
		if err := trash(t); err != nil {
			return err
		}
	}
	fmt.Fprintf(out, "moved %s to Drive trash, restore it from drive.google.com/drive/trash within 30 days\n", name)
	return nil
}

// deleteAllowed passes inside an up-to-date local clone of the repo, otherwise it asks for the crypt password
func deleteAllowed(name string, r *bufio.Reader, out io.Writer) error {
	if url, err := git("remote", "get-url", "origin"); err == nil && url == repoURL(name) {
		if err := gitLoud("fetch", "origin"); err != nil {
			return err
		}
		refs, _ := git("for-each-ref", "--format=%(objectname)", "refs/remotes/origin")
		for _, sha := range strings.Fields(refs) {
			if has, _ := git("branch", "--contains", sha); has == "" {
				return fmt.Errorf("this clone lacks commit %s from Drive, pull before deleting", sha[:12])
			}
		}
		return nil
	}
	stored, _, err := readCryptSecrets()
	if err != nil {
		return err
	}
	got := askSecret(r, out, "Not inside a clone of "+name+". Grotto crypt password (Bitwarden): ")
	cmd := exec.Command("rclone", "reveal", stored)
	cmd.Stderr = os.Stderr
	plain, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("rclone reveal: %v", err)
	}
	if got == "" || got != strings.TrimSpace(string(plain)) {
		return errors.New("wrong password, delete aborted")
	}
	return nil
}

// driveRepo splits a grotto::<remote>:<dir>/<name> (or older gcrypt::rclone://) origin; ok is false for any other kind of origin
func driveRepo() (parent, name string, ok bool) {
	url, err := git("remote", "get-url", "origin")
	target, ok := strings.CutPrefix(url, "grotto::")
	if !ok {
		target, ok = strings.CutPrefix(url, "gcrypt::rclone://")
	}
	if err != nil || !ok || strings.HasPrefix(target, "/") {
		return "", "", false
	}
	target = strings.TrimSuffix(target, "/")
	i := strings.LastIndex(target, "/")
	if i < 0 {
		return "", "", false
	}
	return target[:i], target[i+1:], true
}

// ensureRemote asks before a push creates a new repo on Drive; n points origin at an existing repo instead
func ensureRemote(r *bufio.Reader, out io.Writer) error {
	parent, name, ok := driveRepo()
	if !ok {
		return nil
	}
	// the helper remembers the folder id once it has found the repo, so later pushes skip this Drive lookup
	if id, _ := git("config", "--get", "remote.origin.grotto-folder-id"); id != "" {
		return nil
	}
	dirs, err := rcloneDirs(parent)
	if err == nil && dirs[name] {
		return nil
	}
	fmt.Fprintf(out, "%s/%s does not exist on Drive. Create it? [y/N] ", parent, name)
	line, _ := r.ReadString('\n')
	if a := strings.ToLower(strings.TrimSpace(line)); a == "y" || a == "yes" {
		return nil
	}
	fmt.Fprint(out, "Existing repo to push to instead (name in "+base()+" or full URL): ")
	line, _ = r.ReadString('\n')
	other := strings.TrimSpace(line)
	if other == "" {
		return errors.New("failed to push: no repo given")
	}
	if !strings.Contains(other, "://") {
		if repos, err := rcloneDirs(base()); err != nil || !repos[other] {
			return fmt.Errorf("failed to push: no repo %s in %s", other, base())
		}
	}
	if _, err := git("remote", "set-url", "origin", repoURL(other)); err != nil {
		return fmt.Errorf("failed to push: %v", err)
	}
	fmt.Fprintln(out, "origin now", repoURL(other))
	return nil
}

// repoStatus prints one line: origin, whether it exists on Drive, branch, and unpushed commits since the last fetch
func repoStatus(out io.Writer) error {
	url, err := git("remote", "get-url", "origin")
	if err != nil {
		return errors.New("no origin; run grotto encrypt first")
	}
	drive := "not a Drive repo"
	if parent, name, ok := driveRepo(); ok {
		drive = "missing on Drive (grotto push asks to create it)"
		if dirs, err := rcloneDirs(parent); err == nil && dirs[name] {
			drive = "on Drive"
		}
	}
	branch, _ := git("rev-parse", "--abbrev-ref", "HEAD")
	ahead := "never pushed"
	if n, err := git("rev-list", "--count", "origin/"+branch+".."+branch); err == nil {
		ahead = n + " unpushed"
	}
	prs, _ := git("for-each-ref", "--format=x", prRefs)
	fmt.Fprintf(out, "%s | %s | %s, %s | %d PRs\n", url, drive, branch, ahead, len(strings.Fields(prs)))
	return nil
}
