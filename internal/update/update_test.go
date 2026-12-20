// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package update

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func archive(t *testing.T, goos string, bin []byte) []byte {
	var b bytes.Buffer
	if goos == "windows" {
		zw := zip.NewWriter(&b)
		w, _ := zw.Create("countermark.exe")
		w.Write(bin)
		zw.Close()
		return b.Bytes()
	}
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	tw.WriteHeader(&tar.Header{Name: "README.md", Mode: 0o644, Size: 2, Typeflag: tar.TypeReg})
	tw.Write([]byte("hi"))
	tw.WriteHeader(&tar.Header{Name: "countermark", Mode: 0o755, Size: int64(len(bin)), Typeflag: tar.TypeReg})
	tw.Write(bin)
	tw.Close()
	gz.Close()
	return b.Bytes()
}

// fakeGitHub serves one release with an archive and checksums.txt.
func fakeGitHub(t *testing.T, goos, arch string, bin []byte, badSum bool) *httptest.Server {
	name := ArchiveName("0.2.0", goos, arch)
	data := archive(t, goos, bin)
	sum := sha256.Sum256(data)
	hexSum := hex.EncodeToString(sum[:])
	if badSum {
		hexSum = strings.Repeat("0", 64)
	}
	mux := http.NewServeMux()
	var srv *httptest.Server
	mux.HandleFunc("/repos/countermark-dev/countermark/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(Release{Tag: "v0.2.0", Assets: []Asset{
			{Name: name, URL: srv.URL + "/dl/" + name},
			{Name: "checksums.txt", URL: srv.URL + "/dl/checksums.txt"},
		}})
	})
	mux.HandleFunc("/dl/"+name, func(w http.ResponseWriter, r *http.Request) { w.Write(data) })
	mux.HandleFunc("/dl/checksums.txt", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "%s  countermark_0.2.0_other_arch.tar.gz\n%s  %s\n", strings.Repeat("a", 64), hexSum, name)
	})
	srv = httptest.NewServer(mux)
	return srv
}

func TestApply(t *testing.T) {
	for _, goos := range []string{"linux", "windows"} {
		t.Run(goos, func(t *testing.T) {
			srv := fakeGitHub(t, goos, "amd64", []byte("new binary"), false)
			defer srv.Close()
			u := &Updater{API: srv.URL, Repo: Repo, Current: "0.1.0", OS: goos, Arch: "amd64", HTTP: srv.Client()}
			r, err := u.Latest(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if !Newer(r.Version(), u.Current) {
				t.Fatalf("%s not newer than %s", r.Version(), u.Current)
			}
			exe := filepath.Join(t.TempDir(), "countermark")
			os.WriteFile(exe, []byte("old binary"), 0o755)
			res, err := u.Apply(context.Background(), r, exe)
			if err != nil {
				t.Fatal(err)
			}
			got, _ := os.ReadFile(exe)
			if !res.Updated || string(got) != "new binary" || res.To != "0.2.0" {
				t.Errorf("after update: %+v, binary %q", res, got)
			}
		})
	}
}

func TestBadChecksumChangesNothing(t *testing.T) {
	srv := fakeGitHub(t, "linux", "arm64", []byte("evil"), true)
	defer srv.Close()
	u := &Updater{API: srv.URL, Repo: Repo, Current: "0.1.0", OS: "linux", Arch: "arm64", HTTP: srv.Client()}
	r, err := u.Latest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(t.TempDir(), "countermark")
	os.WriteFile(exe, []byte("old binary"), 0o755)
	if _, err := u.Apply(context.Background(), r, exe); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("err = %v", err)
	}
	if got, _ := os.ReadFile(exe); string(got) != "old binary" {
		t.Errorf("binary changed to %q", got)
	}
}

func TestMissingBuild(t *testing.T) {
	srv := fakeGitHub(t, "linux", "amd64", []byte("x"), false)
	defer srv.Close()
	u := &Updater{API: srv.URL, Repo: Repo, Current: "0.1.0", OS: "plan9", Arch: "386", HTTP: srv.Client()}
	r, _ := u.Latest(context.Background())
	if _, err := u.Apply(context.Background(), r, "x"); err == nil || !strings.Contains(err.Error(), "no build for plan9/386") {
		t.Errorf("err = %v", err)
	}
}

func TestLatestErrors(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	u := &Updater{API: srv.URL, Repo: Repo, Current: "0.1.0", HTTP: srv.Client()}
	if _, err := u.Latest(context.Background()); err == nil || !errors.Is(err, ErrNoRelease) {
		t.Errorf("err = %v", err)
	}
}

func TestNewer(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"0.2.0", "0.1.0", true}, {"0.1.0", "0.2.0", false}, {"0.1.0", "0.1.0", false},
		{"1.0.0", "0.9.9", true}, {"0.1.10", "0.1.9", true}, {"v0.1.1", "0.1.0", true},
		{"0.1.0", "0.1.0-beta.1", true}, {"0.1.0-beta.1", "0.1.0", false}, {"0.1.0-beta.2", "0.1.0-beta.1", true},
	}
	for _, c := range cases {
		if got := Newer(c.a, c.b); got != c.want {
			t.Errorf("Newer(%s, %s) = %v", c.a, c.b, got)
		}
	}
}

func TestManaged(t *testing.T) {
	if Managed("/opt/homebrew/Cellar/countermark/0.1.0/bin/countermark") == "" || Managed(`C:\Users\a\scoop\apps\countermark\current\countermark.exe`) == "" {
		t.Error("package manager install not spotted")
	}
	if Managed("/usr/local/bin/countermark") != "" {
		t.Error("plain install treated as managed")
	}
}

func TestLatestFailsQuietlyAndFast(t *testing.T) {
	slow := make(chan struct{})
	defer close(slow)
	for _, c := range []struct {
		name string
		h    http.HandlerFunc
		want error
	}{
		{"private repo", func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) }, ErrNoRelease},
		{"rate limit 403", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.WriteHeader(http.StatusForbidden)
		}, ErrRateLimited},
		{"rate limit 429", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTooManyRequests) }, ErrRateLimited},
		{"slow", func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-slow:
			case <-r.Context().Done():
			}
		}, ErrUnreachable},
	} {
		srv := httptest.NewServer(c.h)
		u := &Updater{API: srv.URL, Repo: Repo, Current: "0.1.0", HTTP: srv.Client()}
		start := time.Now()
		_, err := u.Latest(context.Background())
		if took := time.Since(start); took > CheckTimeout+300*time.Millisecond {
			t.Errorf("%s: took %s", c.name, took)
		}
		if !errors.Is(err, c.want) {
			t.Errorf("%s: err = %v", c.name, err)
		}
		srv.Close()
	}
	// Offline: nothing listens.
	srv := httptest.NewServer(http.NotFoundHandler())
	addr := srv.URL
	srv.Close()
	u := &Updater{API: addr, Repo: Repo, Current: "0.1.0", HTTP: http.DefaultClient}
	if _, err := u.Latest(context.Background()); !errors.Is(err, ErrUnreachable) {
		t.Errorf("offline: err = %v", err)
	}
}
