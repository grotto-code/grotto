package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
)

// GitHub repos that hold only gcrypt blobs carry this topic, so the apps can list them
const githubTopic = "grotto-encrypted"

func githubURL(slug string) string { return "gcrypt::https://github.com/" + slug + ".git" }

// migrateGitHub moves the current repo's encrypted copy from Drive to a new private GitHub repo.
// GitHub only ever gets gcrypt blobs; the Drive copy stays as the remote drive until the user trashes it.
func migrateGitHub(args []string, in io.Reader, out io.Writer) error {
	if len(args) != 1 || strings.Count(args[0], "/") != 1 {
		return errors.New("usage: grotto migrate-github <owner/repo>")
	}
	slug := args[0]
	parent, name, ok := driveRepo()
	if !ok {
		return errors.New("origin is not a Grotto Drive repo")
	}
	if _, err := git("remote", "get-url", "drive"); err == nil {
		return errors.New("a remote named drive already exists")
	}
	keys := map[string]string{}
	for _, k := range []string{"gcrypt-participants", "gcrypt-signingkey"} {
		v, _ := git("config", "--get", "remote.origin."+k)
		if v == "" {
			return fmt.Errorf("remote.origin.%s is not set, run grotto encrypt first", k)
		}
		keys[k] = v
	}
	// the Drive copy must be complete before origin moves away from it
	if err := pushAll(nil); err != nil {
		return err
	}
	if err := ghRun(out, "repo", "create", slug, "--private", "--description", "Grotto encrypted repo, readable only in Grotto"); err != nil {
		return err
	}
	if err := ghRun(out, "repo", "edit", slug, "--add-topic", githubTopic); err != nil {
		return err
	}
	if _, err := git("remote", "rename", "origin", "drive"); err != nil {
		return err
	}
	if _, err := git("remote", "add", "origin", githubURL(slug)); err != nil {
		return err
	}
	for k, v := range keys {
		if _, err := git("config", "remote.origin."+k, v); err != nil {
			return err
		}
	}
	if err := pushAll(nil); err != nil {
		return fmt.Errorf("push to GitHub failed, the Drive copy is untouched as remote drive: %v", err)
	}
	if b, _ := git("rev-parse", "--abbrev-ref", "HEAD"); b != "" && b != "HEAD" {
		git("branch", "-u", "origin/"+b)
	}
	fmt.Fprintf(out, "migrated: origin is now %s, GitHub stores only encrypted blobs\n", githubURL(slug))
	return offerDriveTrash(parent, name, bufio.NewReader(in), out)
}

// offerDriveTrash asks whether to trash the old Drive copy; LFS objects stay, since they still live on the crypt remote
func offerDriveTrash(parent, name string, r *bufio.Reader, out io.Writer) error {
	target := parent + "/" + name
	fmt.Fprintf(out, "Move the old Drive copy %s to Drive trash? It stays as remote drive otherwise. [y/N] ", target)
	if line, _ := r.ReadString('\n'); strings.ToLower(strings.TrimSpace(line)) != "y" {
		fmt.Fprintln(out, "kept the Drive copy")
		return nil
	}
	fmt.Fprintf(out, "Type %s to confirm: ", name)
	if line, _ := r.ReadString('\n'); strings.TrimSpace(line) != name {
		fmt.Fprintln(out, "kept the Drive copy")
		return nil
	}
	if err := trash(target); err != nil {
		return err
	}
	git("remote", "remove", "drive")
	fmt.Fprintf(out, "moved %s to Drive trash, restore it from drive.google.com/drive/trash within 30 days\n", target)
	return nil
}

func ghRun(out io.Writer, args ...string) error {
	cmd := exec.Command("gh", args...)
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("gh %s: %v", strings.Join(args, " "), err)
	}
	return nil
}
