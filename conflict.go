package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
)

// choose asks until the answer starts with one of letters; a flag answers without asking, EOF gives ""
func choose(r *bufio.Reader, out io.Writer, flag, question, letters string) string {
	if flag != "" {
		return flag
	}
	for {
		fmt.Fprint(out, question)
		line, err := r.ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(line)); a != "" && strings.Contains(letters, a[:1]) {
			return a[:1]
		}
		if err != nil {
			return ""
		}
	}
}

// takeFlags strips the given flags from args and returns the answer letter of the last one found
func takeFlags(args []string, flags map[string]string) ([]string, string) {
	var rest []string
	answer := ""
	for _, a := range args {
		if l, ok := flags[a]; ok {
			answer = l
		} else {
			rest = append(rest, a)
		}
	}
	return rest, answer
}

// freeName adds " (2)", " (3)" and so on before the extension until the name is not taken
func freeName(name string, taken map[string]bool) string {
	dir, base := filepath.Split(name)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	for i := 2; ; i++ {
		if c := fmt.Sprintf("%s (%d)%s", stem, i, ext); !taken[c] {
			return dir + c
		}
	}
}

// filesIn lists the names in a Files folder; a folder that does not exist yet is empty
func filesIn(remote, dir string) (map[string]bool, error) {
	listing, err := rclone("lsf", "--max-depth", "1", filesPath(remote, dir))
	if err != nil && strings.Contains(err.Error(), "exit status 3") {
		return map[string]bool{}, nil
	}
	if err != nil {
		return nil, err
	}
	taken := map[string]bool{}
	for _, l := range strings.Split(listing, "\n") {
		if l = strings.TrimSuffix(strings.TrimSpace(l), "/"); l != "" {
			taken[l] = true
		}
	}
	return taken, nil
}

// diverged lists branches whose copy on Drive has commits this PC lacks; gcrypt would overwrite them silently
func diverged(branches []string) ([]string, error) {
	if err := gitLoud("fetch", "--prune", "origin", "+refs/heads/*:refs/remotes/origin/*", "+"+grottoRefs+"*:"+remoteGrotto+"*"); err != nil {
		return nil, err
	}
	if branches == nil {
		heads, _ := git("for-each-ref", "--format=%(refname:short)", "refs/heads")
		branches = strings.Fields(heads)
	}
	var bad []string
	for _, b := range branches {
		remote := "refs/remotes/origin/" + b
		if _, err := git("rev-parse", "--verify", "-q", remote); err != nil {
			continue
		}
		if _, err := git("merge-base", "--is-ancestor", remote, "refs/heads/"+b); err != nil {
			bad = append(bad, b)
		}
	}
	return bad, nil
}

const grottoRefs, remoteGrotto = "refs/grotto/", "refs/remotes/origin-grotto/"

// upToDate reports whether Drive already has every given branch (nil = all) and every refs/grotto ref, as of the last fetch
func upToDate(branches []string) bool {
	if branches == nil {
		heads, _ := git("for-each-ref", "--format=%(refname:short)", "refs/heads")
		branches = strings.Fields(heads)
	}
	same := func(local, remote string) bool {
		l, _ := git("rev-parse", "-q", "--verify", local)
		r, _ := git("rev-parse", "-q", "--verify", remote)
		return l != "" && l == r
	}
	for _, b := range branches {
		if !same("refs/heads/"+b, "refs/remotes/origin/"+b) {
			return false
		}
	}
	refs, _ := git("for-each-ref", "--format=%(refname)", grottoRefs)
	for _, ref := range strings.Fields(refs) {
		if !same(ref, remoteGrotto+strings.TrimPrefix(ref, grottoRefs)) {
			return false
		}
	}
	return true
}

// push checks for commits on Drive first, then offers rebase, force or abort
func push(args []string, in io.Reader, out io.Writer) error {
	args, flag := takeFlags(args, map[string]string{"--rebase": "p", "--force": "f"})
	warnDontExit()
	useHelper(out)
	warnNested(out)
	r := bufio.NewReader(in)
	if err := ensureRemote(r, out); err != nil {
		return err
	}
	var branches []string
	if len(args) > 0 {
		branches = args
	}
	if flag == "f" {
		return pushForced(branches)
	}
	bad, err := diverged(branches)
	if err != nil {
		return err
	}
	if len(bad) == 0 {
		if upToDate(branches) {
			fmt.Fprintln(out, "Everything up to date, nothing to push.")
			return nil
		}
		return pushAll(branches)
	}
	q := fmt.Sprintf("Drive has commits on %s that this PC does not. [p]ull --rebase then push, [f]orce (drops them from Drive) or [a]bort? ", strings.Join(bad, ", "))
	switch choose(r, out, flag, q, "pfa") {
	case "p":
		current, _ := git("rev-parse", "--abbrev-ref", "HEAD")
		for _, b := range bad {
			if b != current {
				return fmt.Errorf("%s is not checked out; run git checkout %s and grotto push again", b, b)
			}
			if err := gitLoud("pull", "--rebase", "origin", b); err != nil {
				return fmt.Errorf("rebase stopped, fix the conflicts, run git rebase --continue, then grotto push: %v", err)
			}
		}
		return pushAll(branches)
	case "f":
		fmt.Fprint(out, "Type force to drop those commits from Drive: ")
		if line, _ := r.ReadString('\n'); strings.TrimSpace(line) != "force" {
			return errors.New("push aborted")
		}
		return pushForced(branches)
	default:
		return errors.New("push aborted")
	}
}
