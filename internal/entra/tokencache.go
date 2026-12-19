// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package entra

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/cloud"
	"github.com/AzureAD/microsoft-authentication-library-for-go/apps/cache"
	"github.com/zalando/go-keyring"
)

// The MSAL cache holds refresh tokens and is bigger than the Windows
// Credential Manager allows for one entry, so it can't go in the keychain
// whole. A random 256-bit key goes in the OS keychain (Keychain on macOS,
// Credential Manager on Windows, the Secret Service on Linux) and the cache is
// written to a file encrypted with AES-GCM under that key. Without the key,
// the file is useless. With no keychain (a Linux server with no Secret
// Service), tokens stay in memory for the run and doctor says so.

const (
	keyringService = "countermark"
	keyringUser    = "entra-token-cache-key"
	cacheFile      = "entra-tokens.bin"
)

// Keyring stores one secret. The OS keychain implements it.
type Keyring interface {
	Get(service, user string) (string, error)
	Set(service, user, secret string) error
	Delete(service, user string) error
}

type osKeyring struct{}

func (osKeyring) Get(s, u string) (string, error) { return keyring.Get(s, u) }
func (osKeyring) Set(s, u, v string) error        { return keyring.Set(s, u, v) }
func (osKeyring) Delete(s, u string) error        { return keyring.Delete(s, u) }

// ErrNoSecret is returned by a Keyring that has no entry.
var ErrNoSecret = keyring.ErrNotFound

type tokenCache struct {
	dir  string
	ring Keyring

	mu      sync.Mutex
	mem     []byte // the cache when it can't be saved
	saveErr error
}

func newTokenCache(dir string, ring Keyring) *tokenCache {
	if ring == nil {
		ring = osKeyring{}
	}
	return &tokenCache{dir: dir, ring: ring}
}

func (c *tokenCache) path() string { return filepath.Join(c.dir, cacheFile) }

// key returns the cache key, making one the first time.
func (c *tokenCache) key(create bool) ([]byte, error) {
	s, err := c.ring.Get(keyringService, keyringUser)
	if err == nil {
		k, derr := base64.StdEncoding.DecodeString(s)
		if derr == nil && len(k) == 32 {
			return k, nil
		}
	} else if !errors.Is(err, ErrNoSecret) {
		return nil, err
	}
	if !create {
		return nil, ErrNoSecret
	}
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		return nil, err
	}
	if err := c.ring.Set(keyringService, keyringUser, base64.StdEncoding.EncodeToString(k)); err != nil {
		return nil, err
	}
	return k, nil
}

// Replace loads the cache into MSAL.
func (c *tokenCache) Replace(ctx context.Context, u cache.Unmarshaler, _ cache.ReplaceHints) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dir == "" || c.saveErr != nil {
		if c.mem != nil {
			return u.Unmarshal(c.mem)
		}
		return nil
	}
	b, err := os.ReadFile(c.path())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return nil // an unreadable cache means signing in again, not failing
	}
	k, err := c.key(false)
	if err != nil {
		return nil
	}
	plain, err := open(k, b)
	if err != nil {
		return nil
	}
	return u.Unmarshal(plain)
}

// Export saves the cache from MSAL.
func (c *tokenCache) Export(ctx context.Context, m cache.Marshaler, _ cache.ExportHints) error {
	b, err := m.Marshal()
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.mem = b
	if c.dir == "" {
		return nil
	}
	k, err := c.key(true)
	if err != nil {
		c.saveErr = err
		return nil
	}
	sealed, err := seal(k, b)
	if err != nil {
		c.saveErr = err
		return nil
	}
	if err := os.MkdirAll(c.dir, 0o700); err != nil {
		c.saveErr = err
		return nil
	}
	tmp := c.path() + ".tmp"
	if err := os.WriteFile(tmp, sealed, 0o600); err != nil {
		c.saveErr = err
		return nil
	}
	if err := os.Rename(tmp, c.path()); err != nil {
		c.saveErr = err
		return nil
	}
	c.saveErr = nil
	return nil
}

func (c *tokenCache) status() (bool, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dir == "" {
		return false, "tokens are kept for this run only"
	}
	if c.saveErr != nil {
		return false, fmt.Sprintf("tokens can't be saved, so each run signs in again: %s", firstLine(c.saveErr.Error()))
	}
	if _, err := c.ring.Get(keyringService, keyringUser); err != nil && !errors.Is(err, ErrNoSecret) {
		return false, fmt.Sprintf("the OS keychain isn't available, so each run signs in again: %s", firstLine(err.Error()))
	}
	return true, "saved, encrypted with a key in the OS keychain"
}

func (c *tokenCache) delete() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.mem = nil
	if c.dir != "" {
		if err := os.Remove(c.path()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err := c.ring.Delete(keyringService, keyringUser); err != nil && !errors.Is(err, ErrNoSecret) {
		return err
	}
	return nil
}

func seal(key, plain []byte) ([]byte, error) {
	g, err := gcm(key)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, g.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return g.Seal(nonce, nonce, plain, []byte("countermark-entra-cache-v1")), nil
}

func open(key, sealed []byte) ([]byte, error) {
	g, err := gcm(key)
	if err != nil {
		return nil, err
	}
	if len(sealed) < g.NonceSize() {
		return nil, errors.New("the token cache is damaged")
	}
	return g.Open(nil, sealed[:g.NonceSize()], sealed[g.NonceSize():], []byte("countermark-entra-cache-v1"))
}

func gcm(key []byte) (cipher.AEAD, error) {
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

func cloudFor(authority string) cloud.Configuration {
	c := cloud.AzurePublic
	c.ActiveDirectoryAuthorityHost = authority
	return c
}
