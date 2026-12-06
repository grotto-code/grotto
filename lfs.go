package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// Git LFS objects skip gcrypt: a git-lfs standalone transfer agent stores them through rclone.
// Point GROTTO_LFS_REMOTE at an rclone crypt remote so Drive only sees ciphertext.

type lfsMsg struct {
	Event string `json:"event"`
	Oid   string `json:"oid"`
	Path  string `json:"path"`
}

type lfsErr struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func lfsObject(repo, oid string) (string, error) {
	r := os.Getenv("GROTTO_LFS_REMOTE")
	if !oidPattern.MatchString(oid) {
		return "", fmt.Errorf("bad oid %q", oid)
	}
	return fmt.Sprintf("%s:%s/%s/%s/%s", r, repo, oid[:2], oid[2:4], oid), nil
}

func rclone(args ...string) (string, error) {
	cmd := exec.Command("rclone", args...)
	cmd.Stderr = os.Stderr
	// the agent speaks JSON on stdout, so progress inherited from grotto push must stay off
	cmd.Env = append(os.Environ(), "RCLONE_PROGRESS=false", "RCLONE_STATS=0")
	b, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("rclone %s: %v", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(b)), nil
}

// lfsInit makes git-lfs in dir use the grotto agent for every transfer.
func lfsInit(dir string) error {
	for _, kv := range [][2]string{
		{"lfs.standalonetransferagent", "grotto"},
		{"lfs.customtransfer.grotto.path", "grotto"},
		{"lfs.customtransfer.grotto.args", "lfs-agent"},
		{"lfs.customtransfer.grotto.concurrent", "false"},
	} {
		if _, err := git("-C", dir, "config", kv[0], kv[1]); err != nil {
			return err
		}
	}
	return gitLoud("-C", dir, "lfs", "install", "--local")
}

// lfsAgent speaks the git-lfs custom transfer protocol: one JSON message per line each way.
func lfsAgent(in io.Reader, out io.Writer) error {
	repo, repoErr := originRepo()
	if _, err := cryptRemote(); err != nil && repoErr == nil {
		repoErr = err
	}
	gitDir, _ := git("rev-parse", "--absolute-git-dir")
	enc := json.NewEncoder(out)
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var m lfsMsg
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			return err
		}
		switch m.Event {
		case "init":
			if repoErr != nil {
				enc.Encode(map[string]lfsErr{"error": {1, repoErr.Error()}})
			} else {
				enc.Encode(struct{}{})
			}
		case "upload", "download":
			res := map[string]any{"event": "complete", "oid": m.Oid}
			p, err := lfsTransfer(repo, gitDir, m)
			if err != nil {
				res["error"] = lfsErr{1, err.Error()}
			} else if m.Event == "download" {
				res["path"] = p
			}
			enc.Encode(res)
		case "terminate":
			return nil
		}
	}
	return sc.Err()
}

func lfsTransfer(repo, gitDir string, m lfsMsg) (string, error) {
	obj, err := lfsObject(repo, m.Oid)
	if err != nil {
		return "", err
	}
	if m.Event == "upload" {
		// Objects are content-addressed, so one already in the store is the same bytes
		if found, err := rclone("lsf", obj); err == nil && found != "" {
			return "", nil
		}
		_, err := rclone("copyto", m.Path, obj)
		return "", err
	}
	tmp := filepath.Join(gitDir, "lfs", "tmp")
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return "", err
	}
	dst := filepath.Join(tmp, "grotto-"+m.Oid)
	if _, err = rclone("copyto", obj, dst); err != nil {
		return "", err
	}
	// crypt does not tie a file to its name, so a swapped object must fail here
	if err := checkOid(dst, m.Oid); err != nil {
		os.Remove(dst)
		return "", err
	}
	return dst, nil
}

var oidPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

func checkOid(file, oid string) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != oid {
		return fmt.Errorf("LFS object %s came back with hash %s, refusing it", oid, got)
	}
	return nil
}

// originRepo is the repo name at the end of the origin URL, which names its LFS folder.
func originRepo() (string, error) {
	url, err := git("config", "--get", "remote.origin.url")
	if err != nil || url == "" {
		return "", errors.New("no origin remote, run grotto repo create or grotto clone first")
	}
	return path.Base(strings.TrimSuffix(strings.TrimRight(url, "/"), ".git")), nil
}
