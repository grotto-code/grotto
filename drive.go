package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// store is one repo folder: gcrypt keeps every file (manifest, packs) flat inside it
type store interface {
	files() (map[string]remoteFile, error) // name -> file
	get(f remoteFile) ([]byte, error)
	put(name string, old *remoteFile, data []byte) error
}

type remoteFile struct{ id, md5 string }

// ---- local folder, for tests and plain paths ----

type dirStore string

func (d dirStore) files() (map[string]remoteFile, error) {
	ents, err := os.ReadDir(string(d))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	m := map[string]remoteFile{}
	for _, e := range ents {
		p := filepath.Join(string(d), e.Name())
		m[e.Name()] = remoteFile{id: p}
	}
	return m, err
}

func (d dirStore) get(f remoteFile) ([]byte, error) { return os.ReadFile(f.id) }

func (d dirStore) put(name string, _ *remoteFile, data []byte) error {
	if err := os.MkdirAll(string(d), 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(string(d), name), data, 0o644)
}

// ---- Google Drive, with the client and token from the rclone config ----

const folderMime = "application/vnd.google-apps.folder"

type drive struct {
	remote, path string // "gdrive", "Grotto/git/grotto"
	folder       string // resolved folder id, "" until known
	token        string
	cacheKey     string // git config key that remembers the folder id
	http         *http.Client
}

type rcloneRemote struct {
	ClientID, ClientSecret string
	Token                  struct {
		AccessToken  string    `json:"access_token"`
		RefreshToken string    `json:"refresh_token"`
		Expiry       time.Time `json:"expiry"`
	}
}

// readRclone pulls one drive remote's OAuth client and token out of the rclone config
func readRclone(name string) (*rcloneRemote, error) {
	p := os.Getenv("RCLONE_CONFIG")
	if _, err := os.Stat(p); err != nil {
		if p, err = runtimePath(); err != nil {
			return nil, err
		}
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, fmt.Errorf("rclone config: %v (run grotto auth unlock)", err)
	}
	defer f.Close()
	r := &rcloneRemote{}
	in, typ := false, ""
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "[") {
			in = line == "["+name+"]"
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !in || !ok {
			continue
		}
		switch k, v = strings.TrimSpace(k), strings.TrimSpace(v); k {
		case "type":
			typ = v
		case "client_id":
			r.ClientID = v
		case "client_secret":
			r.ClientSecret = v
		case "token":
			if err := json.Unmarshal([]byte(v), &r.Token); err != nil {
				return nil, fmt.Errorf("rclone remote %s: bad token: %v", name, err)
			}
		}
	}
	switch {
	case typ != "drive":
		return nil, fmt.Errorf("rclone remote %s is not a Google Drive remote", name)
	case r.ClientID == "" || r.ClientSecret == "":
		// rclone's shared client is rate limited to minutes per push
		return nil, fmt.Errorf("rclone remote %s has no own client_id; add one with rclone config update", name)
	case r.Token.RefreshToken == "":
		return nil, fmt.Errorf("rclone remote %s is not signed in", name)
	}
	return r, nil
}

func newDrive(remoteName, addr string) (*drive, error) {
	remote, p, ok := strings.Cut(addr, ":")
	if !ok || remote == "" {
		return nil, fmt.Errorf("bad grotto remote %q, want <rclone remote>:<path>", addr)
	}
	d := &drive{remote: remote, path: strings.Trim(p, "/"), http: &http.Client{Timeout: 10 * time.Minute}}
	if remoteName != "" && remoteName != addr {
		d.cacheKey = "remote." + remoteName + ".grotto-folder-id"
		d.folder, _ = git("config", "--get", d.cacheKey)
	}
	return d, d.login()
}

// login reuses a cached access token, else refreshes one with the rclone refresh token
func (d *drive) login() error {
	cache := ""
	if dir, err := runtimeDir(); err == nil {
		cache = filepath.Join(dir, "drive-"+d.remote+".token")
		if b, err := os.ReadFile(cache); err == nil {
			if exp, tok, ok := strings.Cut(string(b), "\n"); ok {
				if t, err := time.Parse(time.RFC3339, exp); err == nil && time.Until(t) > time.Minute {
					d.token = tok
					return nil
				}
			}
		}
	}
	r, err := readRclone(d.remote)
	if err != nil {
		return err
	}
	if time.Until(r.Token.Expiry) > time.Minute {
		d.token = r.Token.AccessToken
		return nil
	}
	resp, err := d.http.PostForm("https://oauth2.googleapis.com/token", url.Values{
		"client_id": {r.ClientID}, "client_secret": {r.ClientSecret},
		"refresh_token": {r.Token.RefreshToken}, "grant_type": {"refresh_token"},
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var t struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&t); err != nil || t.AccessToken == "" {
		return fmt.Errorf("drive sign-in failed (%s); run rclone config reconnect %s:", resp.Status, d.remote)
	}
	d.token = t.AccessToken
	if cache != "" {
		exp := time.Now().Add(time.Duration(t.ExpiresIn) * time.Second).UTC().Format(time.RFC3339)
		os.WriteFile(cache, []byte(exp+"\n"+t.AccessToken), 0o600)
	}
	return nil
}

func runtimeDir() (string, error) {
	p, err := runtimePath()
	if err != nil {
		return "", err
	}
	return filepath.Dir(p), nil
}

// call does one API request, retrying rate limits and server errors a few times
func (d *drive) call(method, u, ctype string, body []byte, out any) error {
	var last error
	for try := 0; try < 4; try++ {
		if try > 0 {
			time.Sleep(time.Duration(500<<(try-1)) * time.Millisecond)
		}
		req, err := http.NewRequest(method, u, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+d.token)
		if ctype != "" {
			req.Header.Set("Content-Type", ctype)
		}
		resp, err := d.http.Do(req)
		if err != nil {
			last = err
			continue
		}
		b, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			last = err
			continue
		}
		if resp.StatusCode == 429 || resp.StatusCode >= 500 || (resp.StatusCode == 403 && bytes.Contains(b, []byte("ateLimit"))) {
			last = fmt.Errorf("drive %s: %s", resp.Status, b)
			continue
		}
		if resp.StatusCode >= 300 {
			return &driveError{resp.StatusCode, fmt.Sprintf("drive %s %s: %s: %s", method, strings.SplitN(u, "?", 2)[0], resp.Status, bytes.TrimSpace(b))}
		}
		if out == nil {
			return nil
		}
		if p, ok := out.(*[]byte); ok {
			*p = b
			return nil
		}
		return json.Unmarshal(b, out)
	}
	return last
}

type driveError struct {
	code int
	msg  string
}

func (e *driveError) Error() string { return e.msg }

func quoteQ(s string) string {
	return "'" + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), "'", `\'`) + "'"
}

type driveFile struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	MD5  string `json:"md5Checksum"`
}

func (d *drive) list(q string) ([]driveFile, error) {
	var all []driveFile
	page := ""
	for {
		v := url.Values{"q": {q + " and trashed=false"}, "fields": {"nextPageToken,files(id,name,md5Checksum)"}, "pageSize": {"1000"}, "spaces": {"drive"}}
		if page != "" {
			v.Set("pageToken", page)
		}
		var r struct {
			Next  string      `json:"nextPageToken"`
			Files []driveFile `json:"files"`
		}
		if err := d.call("GET", "https://www.googleapis.com/drive/v3/files?"+v.Encode(), "", nil, &r); err != nil {
			return nil, err
		}
		all = append(all, r.Files...)
		if page = r.Next; page == "" {
			return all, nil
		}
	}
}

// resolve walks the path from My Drive, creating missing folders when create is set
func (d *drive) resolve(create bool) error {
	parent := "root"
	for _, name := range strings.Split(d.path, "/") {
		got, err := d.list("name=" + quoteQ(name) + " and " + quoteQ(parent) + " in parents and mimeType='" + folderMime + "'")
		if err != nil {
			return err
		}
		if len(got) > 0 {
			parent = got[0].ID
			continue
		}
		if !create {
			return nil
		}
		meta, _ := json.Marshal(map[string]any{"name": name, "mimeType": folderMime, "parents": []string{parent}})
		var f driveFile
		if err := d.call("POST", "https://www.googleapis.com/drive/v3/files?fields=id", "application/json", meta, &f); err != nil {
			return err
		}
		parent = f.ID
	}
	d.folder = parent
	if d.cacheKey != "" {
		git("config", d.cacheKey, parent)
	}
	return nil
}

func (d *drive) files() (map[string]remoteFile, error) {
	if d.folder == "" {
		if err := d.resolve(false); err != nil || d.folder == "" {
			return nil, err // a missing folder is a new repo
		}
	}
	got, err := d.list(quoteQ(d.folder) + " in parents")
	var de *driveError
	if errors.As(err, &de) && de.code == 404 {
		// the cached folder is gone (moved or deleted); look the path up again
		d.folder = ""
		return d.files()
	}
	if err != nil {
		return nil, err
	}
	m := map[string]remoteFile{}
	for _, f := range got {
		if _, dup := m[f.Name]; !dup {
			m[f.Name] = remoteFile{f.ID, f.MD5}
		}
	}
	return m, nil
}

func (d *drive) get(f remoteFile) ([]byte, error) {
	var b []byte
	err := d.call("GET", "https://www.googleapis.com/drive/v3/files/"+f.id+"?alt=media", "", nil, &b)
	return b, err
}

// put overwrites in place when the file exists, so its id (and the phone's cache of it) stays valid
func (d *drive) put(name string, old *remoteFile, data []byte) error {
	if old != nil {
		return d.call("PATCH", "https://www.googleapis.com/upload/drive/v3/files/"+old.id+"?uploadType=media", "application/octet-stream", data, nil)
	}
	if d.folder == "" {
		if err := d.resolve(true); err != nil {
			return err
		}
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	meta, _ := json.Marshal(map[string]any{"name": name, "parents": []string{d.folder}})
	pw, _ := mw.CreatePart(textproto.MIMEHeader{"Content-Type": {"application/json; charset=UTF-8"}})
	pw.Write(meta)
	pw, _ = mw.CreatePart(textproto.MIMEHeader{"Content-Type": {"application/octet-stream"}})
	pw.Write(data)
	mw.Close()
	return d.call("POST", "https://www.googleapis.com/upload/drive/v3/files?uploadType=multipart&fields=id", "multipart/related; boundary="+mw.Boundary(), buf.Bytes(), nil)
}
