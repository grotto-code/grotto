package main

import (
	"bufio"
	"bytes"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

// git-remote-grotto writes gcrypt's exact format but talks to Drive itself in one process, with cached ids.
// URLs: grotto::<rclone remote>:<path> for Drive, grotto::/abs/path for a local folder.

const manifestName = "91bd0c092128cf2e60e1a608c31e92caf1f9c1595f83f2890ef17c0e4881aa0a"

var refLine = regexp.MustCompile(`^[0-9a-f]{40} \S+$`)

type gcryptRepo struct {
	name                      string // git remote name
	st                        store
	localDir                  string // .git/remote-gcrypt, shared with gcrypt so neither refetches the other's packs
	found                     bool
	files                     map[string]remoteFile
	refs, packs, keeps, extns []string
	repoID                    string
	recipients                []string
	sigOK                     func(status string) bool
}

func remoteHelper(args []string, in io.Reader, out io.Writer) error {
	if len(args) < 2 {
		return fmt.Errorf("usage: git-remote-grotto <remote> <url>")
	}
	gitDir := os.Getenv("GIT_DIR")
	if gitDir == "" {
		gitDir = ".git"
	}
	r := &gcryptRepo{name: args[0], localDir: filepath.Join(gitDir, "remote-gcrypt")}
	if strings.HasPrefix(args[1], "/") {
		r.st = dirStore(args[1])
	} else {
		d, err := newDrive(args[0], args[1])
		if err != nil {
			return err
		}
		r.st = d
	}
	connected := false
	connect := func() error {
		if connected {
			return nil
		}
		connected = true
		return r.connect()
	}
	br := bufio.NewReader(in)
	w := bufio.NewWriter(out)
	defer w.Flush()
	for {
		line, err := br.ReadString('\n')
		line = strings.TrimRight(line, "\n")
		switch {
		case line == "capabilities":
			fmt.Fprint(w, "fetch\npush\n\n")
		case line == "list" || line == "list for-push":
			if err := connect(); err != nil {
				return err
			}
			for _, l := range r.refs {
				sha, ref, _ := strings.Cut(l, " ")
				fmt.Fprintf(w, "%s %s\n", sha, ref)
				if ref == "refs/heads/master" {
					fmt.Fprint(w, "@refs/heads/master HEAD\n")
				}
			}
			fmt.Fprint(w, "\n")
		case strings.HasPrefix(line, "fetch "):
			for { // git sends one fetch line per ref, then a blank line; gcrypt fetches every missing pack anyway
				l, _ := br.ReadString('\n')
				if !strings.HasPrefix(l, "fetch ") {
					break
				}
			}
			if err := connect(); err != nil {
				return err
			}
			if err := r.fetch(); err != nil {
				return err
			}
			fmt.Fprint(w, "\n")
		case strings.HasPrefix(line, "push "):
			specs := []string{strings.TrimPrefix(line, "push ")}
			for {
				l, _ := br.ReadString('\n')
				l = strings.TrimRight(l, "\n")
				if !strings.HasPrefix(l, "push ") {
					break
				}
				specs = append(specs, strings.TrimPrefix(l, "push "))
			}
			if err := connect(); err != nil {
				return err
			}
			if err := r.push(specs); err != nil {
				return err
			}
			for _, s := range specs {
				_, dst, _ := strings.Cut(s, ":")
				fmt.Fprintf(w, "ok %s\n", dst)
			}
			fmt.Fprint(w, "\n")
		case line == "":
			return nil
		default:
			return fmt.Errorf("unknown command %q", line)
		}
		w.Flush()
		if err != nil {
			return nil
		}
	}
}

// connect reads the key setup from git config, then the manifest (from the local cache if Drive's md5 matches)
func (r *gcryptRepo) connect() error {
	if err := r.readConfig(); err != nil {
		return err
	}
	if err := os.MkdirAll(r.localDir, 0o755); err != nil {
		return err
	}
	files, err := r.st.files()
	if err != nil {
		return err
	}
	r.files = files
	mf, ok := files[manifestName]
	if !ok {
		return nil // new repo, made on first push
	}
	r.found = true
	enc, err := r.cachedManifest(mf)
	if err != nil {
		return err
	}
	plain, status, err := gpgRun(enc, nil, "--status-fd", "3", "-q", "-d")
	if err != nil {
		return fmt.Errorf("failed to decrypt manifest: %v", err)
	}
	if !strings.Contains(status, "[GNUPG:] ENC_TO ") || !r.sigOK(status) {
		return fmt.Errorf("failed to verify manifest signature")
	}
	for _, l := range strings.Split(string(plain), "\n") {
		switch {
		case refLine.MatchString(l):
			r.refs = append(r.refs, l)
		case strings.HasPrefix(l, "pack :"):
			r.packs = append(r.packs, l)
		case strings.HasPrefix(l, "keep :"):
			r.keeps = append(r.keeps, l)
		case strings.HasPrefix(l, "extn "):
			r.extns = append(r.extns, l)
		case strings.HasPrefix(l, "repo "):
			if f := strings.Fields(l); len(f) > 1 {
				r.repoID = f[1]
			}
		}
	}
	key := "remote." + r.name + ".gcrypt-id"
	if old, _ := git("config", "--get", key); old != "" && old != r.repoID {
		return fmt.Errorf("remote ID changed from %s to %s, someone replaced the repo; run git config --unset %s if you did that yourself", old, r.repoID, key)
	}
	git("config", key, r.repoID)
	return nil
}

// cachedManifest keeps the encrypted manifest next to have_packs, keyed by md5, so an unchanged repo costs one listing
func (r *gcryptRepo) cachedManifest(mf remoteFile) ([]byte, error) {
	cache := filepath.Join(r.localDir, "grotto-manifest")
	if b, err := os.ReadFile(cache); err == nil && mf.md5 != "" {
		if sum := md5.Sum(b); hex.EncodeToString(sum[:]) == mf.md5 {
			return b, nil
		}
	}
	b, err := r.st.get(mf)
	if err == nil {
		os.WriteFile(cache, b, 0o600)
	}
	return b, err
}

// readConfig mirrors gcrypt's read_config: participants give the recipients and the accepted signers
func (r *gcryptRepo) readConfig() error {
	parts, _ := git("config", "--get", "remote."+r.name+".gcrypt-participants")
	if parts == "" {
		parts, _ = git("config", "--get", "gcrypt.participants")
	}
	if parts == "" || parts == "simple" {
		r.recipients = []string{"--throw-keyids", "--default-recipient-self"}
		r.sigOK = func(s string) bool { return strings.Contains(s, "[GNUPG:] GOODSIG ") }
		return nil
	}
	var fprs []string
	for _, p := range strings.Fields(parts) {
		colons, _, err := gpgRun(nil, nil, "--with-colons", "--fingerprint", "-k", p)
		if err != nil {
			fmt.Fprintf(os.Stderr, "grotto: WARNING: skipping missing key %s\n", p)
			continue
		}
		var keyid, fpr, caps string
		for _, l := range strings.Split(string(colons), "\n") {
			f := strings.Split(l, ":")
			if f[0] == "pub" && keyid == "" && len(f) > 11 {
				keyid, caps = f[4], f[11]
			}
			if f[0] == "fpr" && fpr == "" && len(f) > 9 {
				fpr = f[9]
			}
		}
		if fpr == "" {
			continue
		}
		fprs = append(fprs, fpr)
		if strings.Contains(caps, "E") {
			flag := "-R"
			if pub, _ := git("config", "--get", "--bool", "remote."+r.name+".gcrypt-publish-participants"); pub == "true" {
				flag = "-r"
			}
			r.recipients = append(r.recipients, flag, keyid)
		}
	}
	if len(r.recipients) == 0 {
		return fmt.Errorf("no keys to encrypt to for this repo; set git config gcrypt.participants YOURKEYID")
	}
	r.sigOK = func(s string) bool {
		for _, l := range strings.Split(s, "\n") {
			for _, f := range fprs {
				if strings.HasPrefix(l, "[GNUPG:] VALIDSIG ") && strings.HasSuffix(l, f) {
					return true
				}
			}
		}
		return false
	}
	return nil
}

func (r *gcryptRepo) havePath() string { return filepath.Join(r.localDir, "have_packs+") }

// fetch downloads the packs we lack in parallel, checks each name against its hash, decrypts and indexes them
func (r *gcryptRepo) fetch() error {
	have := map[string]bool{}
	if b, err := os.ReadFile(r.havePath()); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			have[l] = true
		}
	}
	type job struct {
		id, key, line string
		data          []byte
		err           error
	}
	var jobs []*job
	for _, p := range r.packs {
		f := strings.Fields(p) // pack :SHA256:<id> <key>
		if len(f) != 3 || have["pack "+f[1]] {
			continue
		}
		id := strings.TrimPrefix(f[1], ":SHA256:")
		if id == f[1] {
			return fmt.Errorf("pack %s: only SHA256 packs are supported", f[1])
		}
		jobs = append(jobs, &job{id: id, key: f[2], line: "pack " + f[1]})
	}
	var wg sync.WaitGroup
	sem := make(chan bool, 4)
	for _, j := range jobs {
		wg.Add(1)
		go func(j *job) {
			defer wg.Done()
			sem <- true
			defer func() { <-sem }()
			rf, ok := r.files[j.id]
			if !ok {
				j.err = fmt.Errorf("pack %s is missing on the remote", j.id)
				return
			}
			j.data, j.err = r.st.get(rf)
		}(j)
	}
	wg.Wait()
	for _, j := range jobs {
		if j.err != nil {
			return j.err
		}
		if sum := sha256.Sum256(j.data); hex.EncodeToString(sum[:]) != j.id {
			return fmt.Errorf("packfile %s does not match digest", j.id)
		}
		pack, _, err := gpgRun(j.data, []byte(j.key), "-q", "--batch", "--no-default-keyring", "--secret-keyring", "/dev/null", "--keyring", "/dev/null", "--passphrase-fd", "3", "-d")
		if err != nil {
			return fmt.Errorf("decrypt pack %s: %v", j.id, err)
		}
		idx := exec.Command("git", "index-pack", "-v", "--stdin")
		idx.Stdin = bytes.NewReader(pack)
		if b, err := idx.CombinedOutput(); err != nil {
			return fmt.Errorf("git index-pack: %v: %s", err, b)
		}
		f, err := os.OpenFile(r.havePath(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		fmt.Fprintln(f, j.line)
		f.Close()
	}
	return nil
}

// push follows gcrypt's do_push and, like it, force-updates refs; grotto push checks Drive for newer commits first.
// shortcut: never repacks (gcrypt merges packs past 25); fine until a repo has hundreds of pushes, then add it
func (r *gcryptRepo) push(specs []string) error {
	if !r.found {
		fmt.Fprintln(os.Stderr, "grotto: setting up new repository")
		r.repoID = ":id:" + randKey(15)
		r.extns = []string{"extn comment"}
		git("config", "remote."+r.name+".gcrypt-id", r.repoID)
	}
	var revs []string
	for _, l := range r.refs {
		sha, _, _ := strings.Cut(l, " ")
		if _, err := git("cat-file", "-e", sha+"^{commit}"); err == nil {
			revs = append(revs, "^"+sha)
		}
	}
	for _, s := range specs {
		src, dst, _ := strings.Cut(strings.TrimPrefix(s, "+"), ":")
		var keep []string
		for _, l := range r.refs {
			if !strings.HasSuffix(l, " "+dst) {
				keep = append(keep, l)
			}
		}
		r.refs = keep
		if src != "" {
			sha, err := git("rev-parse", "--verify", src+"^{}")
			if err != nil {
				return err
			}
			revs = append(revs, src)
			r.refs = append(r.refs, sha+" "+dst)
		}
	}
	objs, err := gitIn(strings.Join(revs, "\n")+"\n", "rev-list", "--objects", "--stdin", "--")
	if err != nil {
		return err
	}
	var packID string
	var packData []byte
	if objs != "" {
		pc := exec.Command("git", "pack-objects", "--stdout", "-q")
		pc.Stdin = strings.NewReader(objs + "\n")
		pc.Stderr = os.Stderr
		raw, err := pc.Output()
		if err != nil {
			return fmt.Errorf("git pack-objects: %v", err)
		}
		key := randKey(63)
		if packData, _, err = gpgRun(raw, []byte(key), "--batch", "--force-mdc", "--compress-algo", "none", "--trust-model=always", "--passphrase-fd", "3", "-c"); err != nil {
			return fmt.Errorf("encrypt pack: %v", err)
		}
		sum := sha256.Sum256(packData)
		packID = hex.EncodeToString(sum[:])
		r.packs = append(r.packs, "pack :SHA256:"+packID+" "+key)
	}
	// same layout as gcrypt's here-document, blank lines included
	manifest := strings.Join(r.refs, "\n") + "\n" + strings.Join(r.packs, "\n") + "\n" + strings.Join(r.keeps, "\n") + "\nrepo " + r.repoID + "\n" + strings.Join(r.extns, "\n") + "\n"
	args := []string{"--batch", "--compress-algo", "none", "--trust-model=always", "-se"}
	args = append(args, r.recipients...)
	if sk := signingKey(r.name); sk != "" {
		args = append(args, "-u", sk)
	}
	enc, _, err := gpgRun([]byte(manifest), nil, args...)
	if err != nil {
		return fmt.Errorf("sign and encrypt manifest: %v", err)
	}
	// pack first: a manifest must never name a pack that is not there yet
	if packData != nil {
		if err := r.st.put(packID, nil, packData); err != nil {
			return err
		}
	}
	var old *remoteFile
	if f, ok := r.files[manifestName]; ok {
		old = &f
	}
	if err := r.st.put(manifestName, old, enc); err != nil {
		return err
	}
	os.WriteFile(filepath.Join(r.localDir, "grotto-manifest"), enc, 0o600)
	return nil
}

func signingKey(remote string) string {
	if k, _ := git("config", "--get", "remote."+remote+".gcrypt-signingkey"); k != "" {
		return k
	}
	k, _ := git("config", "--path", "user.signingkey")
	return k
}

// randKey matches gpg --armor --gen-rand 1 n: n random bytes as base64
func randKey(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return base64.StdEncoding.EncodeToString(b)
}

// gpgRun runs gpg with stdin, an optional passphrase on fd 3 (or a status pipe on fd 3 when pass is nil
// and --status-fd 3 is asked for); it returns stdout and the status text
func gpgRun(stdin, pass []byte, args ...string) ([]byte, string, error) {
	prog, _ := git("config", "--get", "gpg.program")
	if prog == "" {
		prog = "gpg"
	}
	cmd := exec.Command(prog, append([]string{"--no-tty"}, args...)...)
	cmd.Stdin = bytes.NewReader(stdin)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, "", err
	}
	cmd.ExtraFiles = []*os.File{pr}
	var status bytes.Buffer
	statusDone := make(chan bool)
	if pass != nil {
		pw.Write(append(pass, '\n'))
		pw.Close()
		close(statusDone)
	} else {
		// fd 3 is the status pipe: gpg writes, we read
		cmd.ExtraFiles = []*os.File{pw}
		go func() { io.Copy(&status, pr); close(statusDone) }()
	}
	out, err := cmd.Output()
	if pass == nil {
		pw.Close()
	}
	<-statusDone
	pr.Close()
	if err != nil {
		return nil, "", fmt.Errorf("%v: %s", err, bytes.TrimSpace(stderr.Bytes()))
	}
	return out, status.String(), nil
}
