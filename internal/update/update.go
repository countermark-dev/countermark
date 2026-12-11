// Package update replaces the running countermark binary with the latest release.
package update

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Repo is where releases come from.
const Repo = "countermark-dev/countermark"

// CheckTimeout is the longest the lookup of the latest release may take.
const CheckTimeout = time.Second

// Reasons a lookup of the latest release fails. Each is short enough to
// print as it is.
var (
	ErrNoRelease   = errors.New("no public release was found")
	ErrRateLimited = errors.New("GitHub's rate limit was reached; try again later")
	ErrUnreachable = errors.New("GitHub didn't answer in time")
)

// maxArchive caps a download, so a bad server can't fill the disk.
const maxArchive = 200 << 20

// Updater finds and installs releases.
type Updater struct {
	API     string // GitHub API base, https://api.github.com
	Repo    string
	Current string // the running version, like "0.1.0"
	OS      string
	Arch    string
	HTTP    *http.Client
}

// New makes an updater with the defaults.
func New(current string) *Updater {
	return &Updater{API: "https://api.github.com", Repo: Repo, Current: current, OS: runtime.GOOS, Arch: runtime.GOARCH,
		HTTP: &http.Client{Timeout: 5 * time.Minute}}
}

// Release is the part of GitHub's release object that's used here.
type Release struct {
	Tag    string  `json:"tag_name"`
	Assets []Asset `json:"assets"`
}

// Asset is one release file.
type Asset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
}

// Version is the release version without the leading v.
func (r Release) Version() string { return strings.TrimPrefix(r.Tag, "v") }

// ArchiveName is the release file for an OS and CPU, as GoReleaser names it.
func ArchiveName(version, goos, arch string) string {
	ext := ".tar.gz"
	if goos == "windows" {
		ext = ".zip"
	}
	return fmt.Sprintf("countermark_%s_%s_%s%s", version, goos, arch, ext)
}

// Latest returns the newest release. It gives up after CheckTimeout. A
// private repo, no network and GitHub's rate limit each give one of the
// errors above.
func (u *Updater) Latest(ctx context.Context) (*Release, error) {
	ctx, cancel := context.WithTimeout(ctx, CheckTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/repos/%s/releases/latest", u.API, u.Repo), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "countermark/"+u.Current)
	if tok := os.Getenv("GITHUB_TOKEN"); tok != "" && strings.HasPrefix(u.API, "https://api.github.com") {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := u.HTTP.Do(req)
	if err != nil {
		return nil, ErrUnreachable
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusOK:
	case resp.StatusCode == http.StatusNotFound:
		// What GitHub says for a private repo, or one with no releases.
		return nil, ErrNoRelease
	case resp.StatusCode == http.StatusTooManyRequests,
		resp.StatusCode == http.StatusForbidden && resp.Header.Get("X-RateLimit-Remaining") == "0":
		return nil, ErrRateLimited
	default:
		return nil, fmt.Errorf("GitHub said %s when asked for the latest release", resp.Status)
	}
	var r Release
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&r); err != nil {
		if ctx.Err() != nil {
			return nil, ErrUnreachable
		}
		return nil, fmt.Errorf("can't read the release from GitHub: %w", err)
	}
	if r.Tag == "" {
		return nil, errors.New("GitHub returned a release with no tag")
	}
	return &r, nil
}

// Newer reports whether version a is newer than b. Both are like 0.1.0 or 0.2.0-beta.1.
func Newer(a, b string) bool {
	pa, preA := parse(a)
	pb, preB := parse(b)
	for i := 0; i < 3; i++ {
		if pa[i] != pb[i] {
			return pa[i] > pb[i]
		}
	}
	// 0.1.0 is newer than 0.1.0-beta.1.
	if preA == "" || preB == "" {
		return preA == "" && preB != ""
	}
	return preA > preB
}

func parse(v string) ([3]int, string) {
	v = strings.TrimPrefix(v, "v")
	v, pre, _ := strings.Cut(v, "-")
	var out [3]int
	for i, p := range strings.SplitN(v, ".", 3) {
		out[i], _ = strconv.Atoi(p)
	}
	return out, pre
}

// Result says what Apply did.
type Result struct {
	From, To string
	Updated  bool
	Path     string
}

// Apply installs release r over the binary at exe, after checking its checksum.
func (u *Updater) Apply(ctx context.Context, r *Release, exe string) (*Result, error) {
	res := &Result{From: u.Current, To: r.Version(), Path: exe}
	name := ArchiveName(r.Version(), u.OS, u.Arch)
	var archive, sums *Asset
	for i := range r.Assets {
		switch r.Assets[i].Name {
		case name:
			archive = &r.Assets[i]
		case "checksums.txt":
			sums = &r.Assets[i]
		}
	}
	if archive == nil {
		return nil, fmt.Errorf("release %s has no build for %s/%s (looked for %s)", r.Tag, u.OS, u.Arch, name)
	}
	if sums == nil {
		return nil, fmt.Errorf("release %s has no checksums.txt, so the download can't be checked", r.Tag)
	}
	sumText, err := u.get(ctx, sums.URL, 1<<20)
	if err != nil {
		return nil, err
	}
	want, err := findSum(sumText, name)
	if err != nil {
		return nil, err
	}
	data, err := u.get(ctx, archive.URL, maxArchive)
	if err != nil {
		return nil, err
	}
	got := sha256.Sum256(data)
	if hex.EncodeToString(got[:]) != want {
		return nil, fmt.Errorf("checksum of %s doesn't match checksums.txt. Nothing was changed", name)
	}
	bin, err := extract(data, name, binaryName(u.OS))
	if err != nil {
		return nil, err
	}
	if err := replace(exe, bin); err != nil {
		return nil, err
	}
	res.Updated = true
	return res, nil
}

func binaryName(goos string) string {
	if goos == "windows" {
		return "countermark.exe"
	}
	return "countermark"
}

func (u *Updater) get(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "countermark/"+u.Current)
	resp, err := u.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download of %s failed: %s", filepath.Base(url), resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("download failed: %w", err)
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%s is larger than expected", filepath.Base(url))
	}
	return b, nil
}

// findSum reads a GoReleaser checksums.txt: "<sha256>  <file>" per line.
func findSum(text []byte, name string) (string, error) {
	sc := bufio.NewScanner(bytes.NewReader(text))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == name && len(f[0]) == 64 {
			return strings.ToLower(f[0]), nil
		}
	}
	return "", fmt.Errorf("checksums.txt has no line for %s", name)
}

func extract(data []byte, archive, bin string) ([]byte, error) {
	if strings.HasSuffix(archive, ".zip") {
		zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return nil, fmt.Errorf("can't open %s: %w", archive, err)
		}
		for _, f := range zr.File {
			if filepath.Base(f.Name) == bin && !f.FileInfo().IsDir() {
				rc, err := f.Open()
				if err != nil {
					return nil, err
				}
				defer rc.Close()
				return io.ReadAll(io.LimitReader(rc, maxArchive))
			}
		}
		return nil, fmt.Errorf("%s has no %s inside", archive, bin)
	}
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("can't open %s: %w", archive, err)
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("can't read %s: %w", archive, err)
		}
		if h.Typeflag == tar.TypeReg && filepath.Base(h.Name) == bin {
			return io.ReadAll(io.LimitReader(tr, maxArchive))
		}
	}
	return nil, fmt.Errorf("%s has no %s inside", archive, bin)
}

// replace swaps the binary at exe for bin. The new file is written next to
// the old one first, so a failure leaves the old binary in place. Windows
// can't overwrite a running .exe but can rename it, so the old one is moved
// aside to <exe>.old and removed on the next update.
func replace(exe string, bin []byte) error {
	dir := filepath.Dir(exe)
	info, err := os.Stat(exe)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".countermark-new-*")
	if err != nil {
		return fmt.Errorf("can't write to %s: %w. If it was installed by a package manager, update it there", dir, err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(bin); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, info.Mode()|0o111); err != nil {
		return err
	}
	old := exe + ".old"
	_ = os.Remove(old)
	if err := os.Rename(exe, old); err != nil {
		return fmt.Errorf("can't replace %s: %w", exe, err)
	}
	if err := os.Rename(tmpName, exe); err != nil {
		_ = os.Rename(old, exe)
		return fmt.Errorf("can't replace %s: %w", exe, err)
	}
	_ = os.Remove(old) // fails on Windows while the old one runs; the next update removes it
	return nil
}

// Managed says whether a package manager installed the binary, so self-update should defer to it.
func Managed(exe string) string {
	// Backslashes by hand: filepath.ToSlash only changes them on Windows.
	p := strings.ReplaceAll(strings.ToLower(exe), `\`, "/")
	switch {
	case strings.Contains(p, "/cellar/") || strings.Contains(p, "/homebrew/") || strings.Contains(p, "/linuxbrew/"):
		return "brew upgrade countermark"
	case strings.Contains(p, "/scoop/"):
		return "scoop update countermark"
	case strings.Contains(p, "/winget/") || strings.Contains(p, "/microsoft/winget"):
		return "winget upgrade Countermark.Countermark"
	}
	return ""
}
