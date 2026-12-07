// grotto is a gh-like CLI for Grotto: PRs and activity stored as git refs inside
// encrypted (git-remote-gcrypt) repos on Google Drive. No server.

// I spend more time reviewing claude's code than writing it myself >:c

package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

const prRefs = "refs/grotto/prs/"

const usage = `usage:
  grotto repo list
  grotto repo create <name>
  grotto repo delete <name>
  grotto repo status
  grotto encrypt [name]
  grotto clone <repo> [dir]
  grotto push [branch...] [--rebase|--force]
  grotto lfs init
  grotto auth setup|unlock|lock|logout|status
  grotto pair
  grotto put <file or folder> [name] [--rename|--overwrite|--skip]
  grotto ls [folder] | grotto ls --google
  grotto get <name> [dir]
  grotto status
  grotto commit
  grotto migrate <mounted vault dir> [--yes]
  grotto pr create --base <b> --head <h> --title <t> [--body <b>]
  grotto pr list [--state open|merged|closed|all]
  grotto pr view <id>
  grotto pr comment <id> -m <msg>
  grotto pr merge <id>
  grotto pr close <id>
  grotto log [-n N]
  grotto sync
  grotto mirror <remote or url>
  grotto mirror --repo <drive repo> <remote or url>
  grotto migrate-github <owner/repo>
`

func main() {
	// a shell opened before a rename may point RCLONE_CONFIG at a file that is gone; use the opened config instead
	if p, err := runtimePath(); err == nil {
		if _, err := os.Stat(os.Getenv("RCLONE_CONFIG")); err != nil {
			if _, err := os.Stat(p); err == nil {
				os.Setenv("RCLONE_CONFIG", p)
			}
		}
	}
	// git runs this binary as git-remote-grotto (a symlink) for grotto:: remotes
	if path.Base(os.Args[0]) == "git-remote-grotto" {
		if err := remoteHelper(os.Args[1:], os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "grotto:", err)
			os.Exit(1)
		}
		return
	}
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "grotto:", err)
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	switch cmd, rest := args[0], args[1:]; {
	case cmd == "repo" && len(rest) > 0 && rest[0] == "list":
		return repoList(out)
	case cmd == "repo" && len(rest) == 1 && rest[0] == "status":
		return repoStatus(out)
	case cmd == "repo" && len(rest) == 2 && rest[0] == "delete":
		return repoDelete(rest[1], os.Stdin, out)
	case cmd == "repo" && len(rest) == 2 && rest[0] == "create":
		return repoCreate(rest[1])
	case cmd == "encrypt" && len(rest) <= 1:
		return encrypt(rest, out)
	case cmd == "clone" && (len(rest) == 1 || len(rest) == 2):
		return clone(rest)
	case cmd == "push":
		return push(rest, os.Stdin, out)
	case cmd == "lfs" && len(rest) == 1 && rest[0] == "init":
		return lfsInit(".")
	case cmd == "put":
		return put(rest, os.Stdin, out)
	case cmd == "ls":
		return ls(rest, out)
	case cmd == "get":
		return get(rest, out)
	case cmd == "status":
		return status(out)
	case cmd == "commit":
		return commit(out)
	case cmd == "auth":
		return auth(rest, os.Stdin, out)
	case cmd == "pair" && len(rest) == 0:
		return pair(out)
	case cmd == "migrate-github":
		return migrateGitHub(rest, os.Stdin, out)
	case cmd == "migrate":
		return migrate(rest, os.Stdin, out)
	case cmd == "lfs-agent":
		return lfsAgent(os.Stdin, out)
	case cmd == "pr" && len(rest) > 0:
		return pr(rest[0], rest[1:], out)
	case cmd == "log":
		return activity(rest, out)
	case cmd == "sync":
		return syncRefs(out)
	case cmd == "mirror" && len(rest) == 1:
		return mirror(rest[0], out)
	case cmd == "mirror" && len(rest) == 3 && rest[0] == "--repo":
		return mirrorFrom(rest[1], rest[2], out)
	}
	return errors.New(usage)
}

// git runs git and returns trimmed stdout; stderr goes into the error.
func git(args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

// gitLoud runs git with its output passed through (push, fetch, merge, clone).
func gitLoud(args ...string) error {
	cmd := exec.Command("git", args...)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("git %s: %v", strings.Join(args, " "), err)
	}
	return nil
}

// gitProgress runs git with rclone stats turned into one progress bar, so gcrypt uploads show percent, speed and ETA
func gitProgress(args ...string) error {
	start := time.Now()
	cmd := exec.Command("git", args...)
	cmd.Stdout = os.Stderr
	cmd.Env = append(os.Environ(), "RCLONE_PROGRESS=false", "RCLONE_STATS=1s", "RCLONE_STATS_ONE_LINE=true", "RCLONE_STATS_LOG_LEVEL=NOTICE",
		// gcrypt probes files that may not exist yet; whole-command retries made each miss take three round trips
		"RCLONE_RETRIES=1")
	pipe, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	showProgress(pipe, os.Stderr)
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("git %s: %v", strings.Join(args, " "), err)
	}
	if args[0] == "push" {
		fmt.Fprintf(os.Stderr, "done in %s\n", time.Since(start).Round(time.Second))
	}
	return nil
}

var statsLine = regexp.MustCompile(`NOTICE:\s+(\S+ \S+) / (\S+ \S+), (\d+)%, (\S+ \S+), ETA (\S+)`)

// progressBar turns one rclone stats line into a bar; ok is false for any other line
func progressBar(line string) (string, int, bool) {
	m := statsLine.FindStringSubmatch(line)
	if m == nil {
		return "", 0, false
	}
	pct, _ := strconv.Atoi(m[3])
	filled := pct * 24 / 100
	return fmt.Sprintf("  [%s%s] %3d%%  %s / %s  %s  ETA %s", strings.Repeat("#", filled), strings.Repeat("-", 24-filled), pct, m[1], m[2], m[4], m[5]), pct, true
}

// showProgress copies git and gcrypt output, redrawing stats lines in place and dropping gcrypt's rclone warnings
func showProgress(in io.Reader, out io.Writer) {
	sc := bufio.NewScanner(in)
	sc.Split(func(data []byte, atEOF bool) (int, []byte, error) {
		if i := bytes.IndexAny(data, "\r\n"); i >= 0 {
			return i + 1, data[:i], nil
		}
		if atEOF && len(data) > 0 {
			return len(data), data, nil
		}
		return 0, nil, nil
	})
	drawing := false
	for sc.Scan() {
		line := sc.Text()
		if strings.TrimSpace(line) == "" || strings.Contains(line, "rclone support is experimental") || strings.Contains(line, "Early adoptors only") {
			continue
		}
		// redraw in place, 100% included; the next text line ends the bar
		if bar, _, ok := progressBar(line); ok {
			fmt.Fprintf(out, "\r\033[2K%s", bar)
			drawing = true
			continue
		}
		// stats with no percent yet (0 B / 0 B) carry nothing to draw
		if strings.Contains(line, "NOTICE:") && strings.Contains(line, "ETA") {
			continue
		}
		if drawing {
			fmt.Fprintln(out)
			drawing = false
		}
		fmt.Fprintln(out, line)
	}
	if drawing {
		fmt.Fprintln(out)
	}
}

// ---- repos ----

func base() string {
	r := os.Getenv("GROTTO_REMOTE")
	if r == "" {
		r = "gdrive"
	}
	return r + ":Grotto/git"
}

// repoURL mirrors tools/git-triclone: full URLs pass through.
func repoURL(repo string) string {
	if strings.Contains(repo, "::") || strings.Contains(repo, "://") {
		return repo
	}
	if slug, ok := strings.CutPrefix(repo, "github:"); ok {
		return githubURL(slug)
	}
	return "grotto::" + base() + "/" + repo
}

// useHelper moves a gcrypt::rclone:// origin to grotto::, the same repo through the native helper
func useHelper(out io.Writer) {
	url, err := git("remote", "get-url", "origin")
	if err != nil || !strings.HasPrefix(url, "gcrypt::rclone://") {
		return
	}
	next := "grotto::" + strings.TrimPrefix(url, "gcrypt::rclone://")
	if _, err := git("remote", "set-url", "origin", next); err == nil {
		fmt.Fprintln(out, "origin now", next)
	}
}

func repoList(out io.Writer) error {
	cmd := exec.Command("rclone", "lsf", "--dirs-only", base())
	cmd.Stderr = os.Stderr
	b, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("rclone lsf: %v", err)
	}
	for _, l := range strings.Fields(string(b)) {
		fmt.Fprintln(out, strings.TrimSuffix(l, "/"))
	}
	return nil
}

func repoCreate(name string) error {
	if _, err := git("remote", "add", "origin", repoURL(name)); err != nil {
		return err
	}
	return pushAll(nil)
}

func clone(args []string) error {
	repo := args[0]
	dir := path.Base(strings.TrimSuffix(strings.TrimRight(repo, "/"), ".git"))
	if len(args) == 2 {
		dir = args[1]
	}
	// LFS files arrive through the grotto agent, which is only configured after the clone
	os.Setenv("GIT_LFS_SKIP_SMUDGE", "1")
	err := gitLoud(append(ownSigner(), "clone", repoURL(repo), dir)...)
	os.Unsetenv("GIT_LFS_SKIP_SMUDGE")
	if err != nil {
		return err
	}
	if err := gitLoud("-C", dir, "fetch", "origin", "refs/grotto/*:refs/grotto/*"); err != nil {
		return err
	}
	if err := checkoutDefault(dir); err != nil {
		return err
	}
	if attrs, _ := os.ReadFile(path.Join(dir, ".gitattributes")); strings.Contains(string(attrs), "filter=lfs") {
		if err := lfsInit(dir); err != nil {
			return err
		}
		return gitLoud("-C", dir, "lfs", "pull")
	}
	return nil
}

// gcrypt remotes carry no HEAD, so git clone leaves an empty master; check out main, master or the first branch
func checkoutDefault(dir string) error {
	if _, err := git("-C", dir, "rev-parse", "--verify", "-q", "HEAD"); err == nil {
		return nil
	}
	out, _ := git("-C", dir, "for-each-ref", "--format=%(refname:lstrip=3)", "refs/remotes/origin")
	branches := strings.Fields(out)
	if len(branches) == 0 {
		return nil
	}
	pick := branches[0]
	for _, b := range []string{"master", "main"} {
		if slices.Contains(branches, b) {
			pick = b
		}
	}
	return gitLoud("-C", dir, "checkout", pick)
}

var warned bool

// a Drive push takes minutes, and quitting midway can leave packs without the manifest that lists them
func warnDontExit() {
	if !warned {
		fmt.Fprintln(os.Stderr, "[PLEASE DO NOT EXIT THIS PROCESS UNTIL THE TERMINAL SELF-EXITS]")
		warned = true
	}
}

// pushAll pushes the given branches (nil = all) and every refs/grotto ref.
func pushAll(branches []string) error { return runPush(pushArgs(branches, false)) }

// pushForced replaces what the remote has; the grotto helper refuses non fast-forward refspecs without +
func pushForced(branches []string) error { return runPush(pushArgs(branches, true)) }

func runPush(args []string) error {
	if args == nil {
		return nil
	}
	return gitProgress(args...)
}

func pushArgs(branches []string, force bool) []string {
	warnDontExit()
	// one push for branches and PR refs: each gcrypt push pays a full manifest fetch and upload round
	specs := slices.Clone(branches)
	if branches == nil {
		specs = append(specs, "refs/heads/*:refs/heads/*")
	}
	if refs, _ := git("for-each-ref", "refs/grotto/"); refs != "" {
		specs = append(specs, "refs/grotto/*:refs/grotto/*") // an unmatched glob refspec makes git fail
	}
	if len(specs) == 0 {
		return nil
	}
	for i := range specs {
		if force {
			specs[i] = "+" + specs[i]
		}
	}
	return append([]string{"push", "origin"}, specs...)
}

// ---- events ----

type Event struct {
	Type   string `json:"type"` // create, comment, merge, close
	Author string `json:"author"`
	Time   string `json:"time"`
	Title  string `json:"title,omitempty"`
	Body   string `json:"body,omitempty"`
	Base   string `json:"base,omitempty"`
	Head   string `json:"head,omitempty"`
	Commit string `json:"commit,omitempty"` // merge commit
}

type PR struct {
	ID                       int
	State, Title, Body       string
	Base, Head, Author, Time string
	Events                   []Event
}

// author is "Name <email>" from git config or GIT_AUTHOR_* env.
func author() string {
	id, _ := git("var", "GIT_AUTHOR_IDENT")
	if i := strings.LastIndex(id, ">"); i >= 0 {
		id = id[:i+1]
	}
	return id
}

func emptyTree() (string, error) {
	return git("hash-object", "-w", "-t", "tree", "/dev/null")
}

func prRef(id int) string { return prRefs + strconv.Itoa(id) }

// appendEvent adds one empty-tree commit carrying ev as JSON to the PR chain.
func appendEvent(id int, ev Event) error {
	ev.Author, ev.Time = author(), time.Now().UTC().Format(time.RFC3339)
	msg, _ := json.Marshal(ev)
	tree, err := emptyTree()
	if err != nil {
		return err
	}
	old, _ := git("rev-parse", "-q", "--verify", prRef(id))
	args := []string{"commit-tree", tree, "-m", string(msg)}
	if old != "" {
		args = append(args, "-p", old)
	} else if ev.Type != "create" {
		return fmt.Errorf("no PR #%d", id)
	}
	sha, err := git(args...)
	if err != nil {
		return err
	}
	// old value guards against a concurrent writer (empty old = must not exist)
	_, err = git("update-ref", prRef(id), sha, old)
	return err
}

func events(ref string) ([]Event, error) {
	out, err := git("log", "-z", "--reverse", "--format=%B", ref)
	if err != nil {
		return nil, err
	}
	var evs []Event
	for _, m := range strings.Split(out, "\x00") {
		if m = strings.TrimSpace(m); m == "" {
			continue
		}
		var ev Event
		if err := json.Unmarshal([]byte(m), &ev); err != nil {
			return nil, fmt.Errorf("%s: bad event %q: %v", ref, m, err)
		}
		evs = append(evs, ev)
	}
	return evs, nil
}

func loadPR(id int) (*PR, error) {
	evs, err := events(prRef(id))
	if err != nil {
		return nil, fmt.Errorf("no PR #%d", id)
	}
	p := &PR{ID: id, State: "open", Events: evs}
	for _, ev := range evs {
		switch ev.Type {
		case "create":
			p.Title, p.Body, p.Base, p.Head, p.Author, p.Time = ev.Title, ev.Body, ev.Base, ev.Head, ev.Author, ev.Time
		case "merge":
			p.State = "merged"
		case "close":
			p.State = "closed"
		}
	}
	return p, nil
}

func prIDs(prefix string) ([]int, error) {
	out, err := git("for-each-ref", "--format=%(refname)", prefix)
	if err != nil {
		return nil, err
	}
	var ids []int
	for _, r := range strings.Fields(out) {
		if n, err := strconv.Atoi(strings.TrimPrefix(r, prefix)); err == nil {
			ids = append(ids, n)
		}
	}
	sort.Ints(ids)
	return ids, nil
}

// ---- pr ----

// parse lets flags appear before or after positional args.
func parse(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return pos, nil
		}
		pos = append(pos, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

func idArg(pos []string) (int, error) {
	if len(pos) != 1 {
		return 0, errors.New("need exactly one PR id")
	}
	return strconv.Atoi(strings.TrimPrefix(pos[0], "#"))
}

func pr(sub string, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("pr "+sub, flag.ContinueOnError)
	baseB := fs.String("base", "", "base branch")
	head := fs.String("head", "", "head branch")
	title := fs.String("title", "", "title")
	body := fs.String("body", "", "body")
	state := fs.String("state", "open", "open|merged|closed|all")
	msg := fs.String("m", "", "comment")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}

	if sub == "list" {
		return prList(*state, out)
	}
	if sub == "create" {
		if *baseB == "" || *head == "" || *title == "" {
			return errors.New("pr create needs --base, --head and --title")
		}
		for _, b := range []string{*baseB, *head} {
			if _, err := git("rev-parse", "--verify", "-q", "refs/heads/"+b); err != nil {
				return fmt.Errorf("no local branch %q", b)
			}
		}
		ids, err := prIDs(prRefs)
		if err != nil {
			return err
		}
		id := 1
		if len(ids) > 0 {
			id = ids[len(ids)-1] + 1
		}
		if err := appendEvent(id, Event{Type: "create", Title: *title, Body: *body, Base: *baseB, Head: *head}); err != nil {
			return err
		}
		fmt.Fprintf(out, "#%d\n", id)
		return nil
	}

	id, err := idArg(pos)
	if err != nil {
		return err
	}
	p, err := loadPR(id)
	if err != nil {
		return err
	}
	switch sub {
	case "view":
		prView(p, out)
		return nil
	case "comment":
		if *msg == "" {
			return errors.New("pr comment needs -m")
		}
		return appendEvent(id, Event{Type: "comment", Body: *msg})
	case "close":
		if p.State != "open" {
			return fmt.Errorf("PR #%d is %s", id, p.State)
		}
		return appendEvent(id, Event{Type: "close"})
	case "merge":
		if p.State != "open" {
			return fmt.Errorf("PR #%d is %s", id, p.State)
		}
		return prMerge(p, out)
	}
	return errors.New(usage)
}

func prMerge(p *PR, out io.Writer) error {
	prev, _ := git("symbolic-ref", "-q", "--short", "HEAD")
	if err := gitLoud("checkout", "-q", p.Base); err != nil {
		return err
	}
	if err := gitLoud("merge", "--no-ff", "-m", fmt.Sprintf("Merge PR #%d: %s", p.ID, p.Title), p.Head); err != nil {
		return err // left on base mid-merge so the user can resolve; nothing recorded
	}
	sha, err := git("rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if err := appendEvent(p.ID, Event{Type: "merge", Commit: sha}); err != nil {
		return err
	}
	if prev != "" && prev != p.Base {
		if err := gitLoud("checkout", "-q", prev); err != nil {
			return err
		}
	}
	fmt.Fprintf(out, "merged #%d into %s (%s)\n", p.ID, p.Base, sha[:12])
	return nil
}

func prList(state string, out io.Writer) error {
	ids, err := prIDs(prRefs)
	if err != nil {
		return err
	}
	for _, id := range ids {
		p, err := loadPR(id)
		if err != nil {
			return err
		}
		if state == "all" || state == p.State {
			fmt.Fprintf(out, "#%d\t%s\t%s\t%s <- %s\n", p.ID, p.State, p.Title, p.Base, p.Head)
		}
	}
	return nil
}

func prView(p *PR, out io.Writer) {
	fmt.Fprintf(out, "#%d %s [%s]\n%s wants to merge %s into %s\nopened %s\n", p.ID, p.Title, p.State, p.Author, p.Head, p.Base, p.Time)
	if p.Body != "" {
		fmt.Fprintf(out, "\n%s\n", p.Body)
	}
	for _, ev := range p.Events[1:] {
		fmt.Fprintf(out, "\n-- %s %s %s\n", ev.Time, ev.Author, ev.Type)
		if ev.Body != "" {
			fmt.Fprintln(out, ev.Body)
		}
		if ev.Commit != "" {
			fmt.Fprintln(out, "commit", ev.Commit)
		}
	}
}

// ---- log ----

func activity(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("log", flag.ContinueOnError)
	n := fs.Int("n", 30, "max entries")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	lines, err := activityLines(func(a string) string { return a })
	if err != nil {
		return err
	}
	for i, l := range lines {
		if i == *n {
			break
		}
		fmt.Fprintf(out, "%s  %s\n", l.t, l.s)
	}
	return nil
}

type activityLine struct{ t, s string }

// activityLines is every PR event and branch tip, newest first; who formats each author
func activityLines(who func(string) string) ([]activityLine, error) {
	var lines []activityLine
	ids, err := prIDs(prRefs)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		p, err := loadPR(id)
		if err != nil {
			return nil, err
		}
		for _, ev := range p.Events {
			s := fmt.Sprintf("%s %s PR #%d", who(ev.Author), ev.Type, id)
			if ev.Type == "create" {
				s += ": " + ev.Title
			}
			lines = append(lines, activityLine{ev.Time, s})
		}
	}
	tips, err := git("for-each-ref", "--format=%(committerdate:iso-strict)\t%(refname:short) @ %(objectname:short) %(subject)", "refs/heads/")
	if err != nil {
		return nil, err
	}
	for _, l := range strings.Split(tips, "\n") {
		if t, s, ok := strings.Cut(l, "\t"); ok {
			if tt, err := time.Parse(time.RFC3339, t); err == nil {
				t = tt.UTC().Format(time.RFC3339) // same format as events so they sort together
			}
			lines = append(lines, activityLine{t, "branch " + s})
		}
	}
	sort.SliceStable(lines, func(i, j int) bool { return lines[i].t > lines[j].t })
	return lines, nil
}

// ---- sync ----

// syncRefs fetches branches and PR chains, merges PR chains, then pushes.
// PR chains are append-only event logs: if both sides added events, local-only
// events are replayed on top of the remote chain. If the chains share no root,
// two clones picked the same id offline, so the local PR moves to a free id.
func syncRefs(out io.Writer) error {
	const tmp = "refs/grotto-fetch/prs/"
	if err := gitLoud("fetch", "origin", "+refs/grotto/prs/*:"+tmp+"*"); err != nil {
		return err
	}
	if err := gitLoud("fetch", "origin"); err != nil {
		return err
	}
	remote, err := prIDs(tmp)
	if err != nil {
		return err
	}
	var renamed []int
	for _, id := range remote {
		r, _ := git("rev-parse", tmp+strconv.Itoa(id))
		l, _ := git("rev-parse", "-q", "--verify", prRef(id))
		switch {
		case l == "" || isAncestor(l, r):
			_, err = git("update-ref", prRef(id), r)
		case isAncestor(r, l):
			// local is ahead; push handles it
		default:
			if mb, _ := git("merge-base", l, r); mb == "" {
				renamed = append(renamed, id)
				continue
			}
			err = replay(id, r, l)
		}
		if err != nil {
			return err
		}
		git("update-ref", "-d", tmp+strconv.Itoa(id))
	}
	for _, id := range renamed {
		ids, _ := prIDs(prRefs)
		top, _ := prIDs(tmp) // still-pending remote ids must stay free
		next := max(ids[len(ids)-1], top[len(top)-1]) + 1
		l, _ := git("rev-parse", prRef(id))
		r, _ := git("rev-parse", tmp+strconv.Itoa(id))
		if _, err := git("update-ref", prRef(next), l, ""); err != nil {
			return err
		}
		if _, err := git("update-ref", prRef(id), r, l); err != nil {
			return err
		}
		git("update-ref", "-d", tmp+strconv.Itoa(id))
		fmt.Fprintf(out, "PR id clash: your #%d is now #%d\n", id, next)
	}
	push, err := syncBranches(out)
	if err != nil {
		return err
	}
	return pushAll(push)
}

// syncBranches fast-forwards local branches that are behind origin and
// returns the ones safe to push. Diverged branches are reported and skipped.
func syncBranches(out io.Writer) ([]string, error) {
	cur, _ := git("symbolic-ref", "-q", "--short", "HEAD")
	heads, err := git("for-each-ref", "--format=%(refname:short)", "refs/heads/")
	if err != nil {
		return nil, err
	}
	push := []string{}
	for _, b := range strings.Fields(heads) {
		l, _ := git("rev-parse", "refs/heads/"+b)
		r, _ := git("rev-parse", "-q", "--verify", "refs/remotes/origin/"+b)
		switch {
		case r == "" || isAncestor(r, l):
			push = append(push, b)
		case isAncestor(l, r) && b == cur:
			if err := gitLoud("merge", "-q", "--ff-only", r); err != nil {
				return nil, err
			}
		case isAncestor(l, r):
			if _, err := git("update-ref", "refs/heads/"+b, r, l); err != nil {
				return nil, err
			}
		default:
			fmt.Fprintf(out, "branch %s diverged from origin, not pushed; merge or rebase it\n", b)
		}
	}
	return push, nil
}

func isAncestor(a, b string) bool {
	_, err := git("merge-base", "--is-ancestor", a, b)
	return err == nil
}

// replay re-commits the local-only events of a PR on top of the remote chain.
func replay(id int, remote, local string) error {
	shas, err := git("rev-list", "--reverse", remote+".."+local)
	if err != nil {
		return err
	}
	tip := remote
	for _, sha := range strings.Fields(shas) {
		msg, err := git("log", "-1", "--format=%B", sha)
		if err != nil {
			return err
		}
		tree, _ := emptyTree()
		if tip, err = git("commit-tree", tree, "-p", tip, "-m", msg); err != nil {
			return err
		}
	}
	_, err = git("update-ref", prRef(id), tip, local)
	return err
}
