// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package entra

import (
	"errors"
	"os"
	"path/filepath"
)

// SealedFile is a small file encrypted with the same keychain key as the
// Entra token cache. Other sign-ins, such as Databricks OAuth, keep their
// tokens in one.
type SealedFile struct {
	c    *tokenCache
	name string
}

// NewSealedFile returns a sealed file named name in dir. A nil ring uses the
// OS keychain.
func NewSealedFile(dir, name string, ring Keyring) *SealedFile {
	return &SealedFile{c: newTokenCache(dir, ring), name: name}
}

func (f *SealedFile) path() string { return filepath.Join(f.c.dir, f.name) }

// Load returns the file's contents, or nil when there is none or it can't
// be opened: that means signing in again, not failing.
func (f *SealedFile) Load() []byte {
	f.c.mu.Lock()
	defer f.c.mu.Unlock()
	if f.c.dir == "" || f.c.saveErr != nil {
		return f.c.mem
	}
	b, err := os.ReadFile(f.path())
	if err != nil {
		return nil
	}
	k, err := f.c.key(false)
	if err != nil {
		return nil
	}
	plain, err := open(k, b)
	if err != nil {
		return nil
	}
	return plain
}

// Save writes the contents. When they can't be saved, they're kept in
// memory for the run, and Status says why.
func (f *SealedFile) Save(b []byte) {
	f.c.mu.Lock()
	defer f.c.mu.Unlock()
	f.c.mem = b
	if f.c.dir == "" {
		return
	}
	k, err := f.c.key(true)
	if err == nil {
		var sealed []byte
		if sealed, err = seal(k, b); err == nil {
			if err = os.MkdirAll(f.c.dir, 0o700); err == nil {
				tmp := f.path() + ".tmp"
				if err = os.WriteFile(tmp, sealed, 0o600); err == nil {
					err = os.Rename(tmp, f.path())
				}
			}
		}
	}
	f.c.saveErr = err
}

// Status says whether the file is saved, in words for doctor.
func (f *SealedFile) Status() (bool, string) { return f.c.status() }

// Delete removes the file. The keychain key stays: the Entra cache uses it too.
func (f *SealedFile) Delete() error {
	f.c.mu.Lock()
	defer f.c.mu.Unlock()
	f.c.mem = nil
	if f.c.dir == "" {
		return nil
	}
	if err := os.Remove(f.path()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
