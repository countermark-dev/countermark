// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package model

// FileError is a problem with a file the user wrote, such as a question
// file. The command stops with exit code 2, like a problem in the config,
// because the fix is in the file, not in a connection.
type FileError struct {
	Path    string // the file, as written in the config
	Problem string // what is wrong, as a sentence without the final dot
	Fix     string // what to change, as a sentence without the final dot
	Err     error  // the underlying error, if any
}

func (e *FileError) Error() string { return e.Path + ": " + e.Problem }

func (e *FileError) Unwrap() error { return e.Err }
