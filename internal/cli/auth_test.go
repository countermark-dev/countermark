package cli

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/countermark-dev/countermark/internal/entra"
)

type testRing struct {
	mu sync.Mutex
	m  map[string]string
}

func (r *testRing) Get(s, u string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, ok := r.m[s+"/"+u]
	if !ok {
		return "", entra.ErrNoSecret
	}
	return v, nil
}

func (r *testRing) Set(s, u, v string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.m == nil {
		r.m = map[string]string{}
	}
	r.m[s+"/"+u] = v
	return nil
}

func (r *testRing) Delete(s, u string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.m, s+"/"+u)
	return nil
}

func TestAuthSignout(t *testing.T) {
	dir := t.TempDir()
	ring := &testRing{}
	_ = ring.Set("countermark", "entra-token-cache-key", "k")
	oldDir, oldRing := SignInDir, SignInKeyring
	SignInDir, SignInKeyring = dir, ring
	defer func() { SignInDir, SignInKeyring = oldDir, oldRing }()
	for _, f := range []string{"entra-tokens.bin", "databricks-tokens.bin", "keep.txt"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r := cm(t, "auth", "signout")
	if r.code != 0 || !strings.Contains(r.out, "Signed out. The next command asks who to sign in as.") {
		t.Fatalf("%d\n%s%s", r.code, r.out, r.err)
	}
	left, _ := os.ReadDir(dir)
	if len(left) != 1 || left[0].Name() != "keep.txt" || len(ring.m) != 0 {
		t.Fatalf("left %v, keychain %v", left, ring.m)
	}
	r = cm(t, "auth", "signout")
	if r.code != 0 || !strings.Contains(r.out, "No saved sign-ins.") {
		t.Fatalf("second: %d\n%s%s", r.code, r.out, r.err)
	}
	r = cm(t, "auth", "logout")
	if r.code != ExitConfig || !strings.Contains(r.out+r.err, entra.SignOutCommand) {
		t.Fatalf("unknown: %d\n%s%s", r.code, r.out, r.err)
	}
}
