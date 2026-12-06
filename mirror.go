// Reviewed the auth flow - didn't find anything catastrophically bad but be mindful of error handling in 'func mirrorFrom()' :P, it seems it can put plaintext on disk, this is why you review your code people.

package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
)

// local chain of the exported activity; outside refs/grotto/ so grotto push never sends it to Drive
const mirrorRef = "refs/grotto-mirror/activity"

// mirror pushes branches and tags to a plain git remote (GitHub, Codeberg), plus the PRs and activity
// as Markdown on the orphan branch grotto-activity, since those hosts never show refs/grotto/*
func mirror(remote string, out io.Writer) error {
	fmt.Fprintln(out, "note: mirrored commits keep their author names and emails")
	tree, err := activityTree()
	if err != nil {
		return err
	}
	commit, err := activityCommit(tree)
	if err != nil {
		return err
	}
	// branches and tags fast-forward only; the generated activity branch may be replaced
	if err := gitLoud("push", remote, "refs/heads/*:refs/heads/*", "refs/tags/*:refs/tags/*", "+"+commit+":refs/heads/grotto-activity"); err != nil {
		return err
	}
	fmt.Fprintf(out, "Mirrored to %s, activity on branch grotto-activity (%s)\n", remote, commit[:7])
	return nil
}

// mirrorFrom mirrors a Drive repo without a working copy: a bare clone in $XDG_RUNTIME_DIR (RAM, so the
// plaintext never reaches the disk), the usual mirror push, then the clone is deleted, also on failure
func mirrorFrom(repo, remote string, out io.Writer) error {
	base, err := runtimeDir()
	if err != nil {
		return fmt.Errorf("no RAM folder for the clone: %w", err)
	}
	if err := os.MkdirAll(base, 0o700); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(base, "mirror-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(stop)
	go func() {
		<-stop
		os.RemoveAll(tmp)
		os.Exit(130)
	}()
	dir := tmp + "/repo.git"
	if err := gitLoud(append(ownSigner(), "clone", "--bare", "-q", repoURL(repo), dir)...); err != nil {
		return err
	}
	// a clone only brings branches and tags; the PR chains are needed for the activity pages
	if _, err := git("-C", dir, "fetch", "-q", "origin", "refs/grotto/*:refs/grotto/*"); err != nil {
		return fmt.Errorf("fetching PRs failed, activity left as it was: %w", err)
	}
	back, err := os.Getwd()
	if err != nil {
		return err
	}
	if err := os.Chdir(dir); err != nil {
		return err
	}
	defer os.Chdir(back)
	return mirror(remote, out)
}

// activityCommit reuses the last activity commit when nothing changed, else adds one on top of it
func activityCommit(tree string) (string, error) {
	old, _ := git("rev-parse", "-q", "--verify", mirrorRef)
	if old != "" {
		if t, _ := git("rev-parse", old+"^{tree}"); t == tree {
			return old, nil
		}
	}
	args := []string{"commit-tree", tree, "-m", "Update activity"}
	if old != "" {
		args = append(args, "-p", old)
	}
	sha, err := git(args...)
	if err != nil {
		return "", err
	}
	_, err = git("update-ref", mirrorRef, sha)
	return sha, err
}

// activityTree writes ACTIVITY.md and prs/<id>.md as git objects and returns the root tree
func activityTree() (string, error) {
	ids, err := prIDs(prRefs)
	if err != nil {
		return "", err
	}
	var prs []*PR
	var prEntries []string
	for _, id := range ids {
		p, err := loadPR(id)
		if err != nil {
			return "", err
		}
		prs = append(prs, p)
		blob, err := blob(prMarkdown(p))
		if err != nil {
			return "", err
		}
		prEntries = append(prEntries, fmt.Sprintf("100644 blob %s\t%d.md", blob, id))
	}
	lines, err := activityLines(name)
	if err != nil {
		return "", err
	}
	act, err := blob(activityMarkdown(prs, lines))
	if err != nil {
		return "", err
	}
	root := []string{"100644 blob " + act + "\tACTIVITY.md"}
	if len(prEntries) > 0 {
		sub, err := mktree(prEntries)
		if err != nil {
			return "", err
		}
		root = append(root, "040000 tree "+sub+"\tprs")
	}
	return mktree(root)
}

// name drops the email from "Name <email>", so the public pages show names only
func name(author string) string {
	if i := strings.Index(author, " <"); i >= 0 {
		return author[:i]
	}
	return author
}

func activityMarkdown(prs []*PR, lines []activityLine) string {
	var b strings.Builder
	b.WriteString("# Activity\n\nExported by grotto from the encrypted repo. Pull requests and comments live as git refs there.\n\n## Pull requests\n\n")
	if len(prs) == 0 {
		b.WriteString("None yet.\n")
	}
	for i := len(prs) - 1; i >= 0; i-- {
		p := prs[i]
		fmt.Fprintf(&b, "- [#%d %s](prs/%d.md) - %s, %s into %s, opened by %s\n", p.ID, p.Title, p.ID, p.State, p.Head, p.Base, name(p.Author))
	}
	b.WriteString("\n## Recent activity\n\n")
	for i, l := range lines {
		if i == 100 {
			break
		}
		fmt.Fprintf(&b, "- %s %s\n", l.t, l.s)
	}
	return b.String()
}

func prMarkdown(p *PR) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s (#%d)\n\nState: %s  \nBranch: %s into %s  \nOpened by %s on %s\n", p.Title, p.ID, p.State, p.Head, p.Base, name(p.Author), p.Time)
	if p.Body != "" {
		fmt.Fprintf(&b, "\n%s\n", p.Body)
	}
	if len(p.Events) > 1 {
		b.WriteString("\n## Timeline\n")
	}
	for _, ev := range p.Events[1:] {
		verb := map[string]string{"comment": "commented", "merge": "merged this", "close": "closed this"}[ev.Type]
		if verb == "" {
			verb = ev.Type
		}
		fmt.Fprintf(&b, "\n### %s %s on %s\n", name(ev.Author), verb, ev.Time)
		if ev.Commit != "" {
			fmt.Fprintf(&b, "\nMerge commit %s\n", ev.Commit)
		}
		if ev.Body != "" {
			fmt.Fprintf(&b, "\n%s\n", ev.Body)
		}
	}
	return b.String()
}

func blob(content string) (string, error) {
	return gitIn(content, "hash-object", "-w", "--stdin")
}

func mktree(entries []string) (string, error) {
	return gitIn(strings.Join(entries, "\n")+"\n", "mktree")
}

// gitIn is git with stdin
func gitIn(stdin string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Stderr = os.Stderr
	b, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %v", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(b)), nil
}
