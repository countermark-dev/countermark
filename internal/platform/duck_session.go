// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/countermark-dev/countermark/internal/model"
)

// duckSession is one duckdb process kept open for a run of many small
// queries, such as discovery's. Starting duckdb takes 20 to 200 ms, which
// is most of the time a small query takes. The settings that limit DuckDB
// to the folders of the files are applied once, when it starts, and locked.
// Each script is followed by a marker query, so the results can be told
// apart: a SELECT that works prints one result, [] when it has no rows, and
// one that fails prints nothing on stdout and its error on stderr.
type duckSession struct {
	mu     sync.Mutex
	cmd    *exec.Cmd
	in     io.WriteCloser
	dec    *json.Decoder
	errBuf *lockedBuffer
	n      int
	dead   bool
}

type lockedBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

// take returns what was written since the last take.
func (l *lockedBuffer) take() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := l.b.String()
	l.b.Reset()
	return s
}

// startDuckSession starts duckdb with an in-memory database and the setup.
func startDuckSession(ctx context.Context, command, setup string) (*duckSession, error) {
	cmd := exec.CommandContext(ctx, command, "-json", ":memory:")
	// DuckDB 2 changes its output when it thinks an AI agent runs it.
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "AI_AGENT=") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	s := &duckSession{cmd: cmd, in: in, errBuf: &lockedBuffer{}}
	cmd.Stderr = s.errBuf
	if err := cmd.Start(); err != nil {
		var nf *exec.Error
		if errors.As(err, &nf) || errors.Is(err, os.ErrNotExist) {
			return nil, &duckNotFound{command: command}
		}
		return nil, err
	}
	s.dec = json.NewDecoder(bufio.NewReader(out))
	s.dec.UseNumber()
	s.mu.Lock()
	_, err = s.send(ctx, setup, -1)
	s.mu.Unlock()
	if err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

// send writes a script and reads every result up to the marker after it.
// want is how many results the script prints when it works, or -1 when it
// isn't known. The caller holds mu.
func (s *duckSession) send(ctx context.Context, script string, want int) ([][]map[string]any, error) {
	if s.dead {
		return nil, errors.New("duckdb has stopped")
	}
	s.n++
	marker := fmt.Sprintf("cm-end-%d", s.n)
	_ = s.errBuf.take()
	if _, err := io.WriteString(s.in, script+"\nSELECT '"+marker+"' AS cm_end;\n"); err != nil {
		return nil, s.died(err)
	}
	var results [][]map[string]any
	for {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var v []map[string]any
		if err := s.dec.Decode(&v); err != nil {
			return nil, s.died(err)
		}
		if len(v) == 1 && v[0]["cm_end"] == marker {
			break
		}
		results = append(results, v)
	}
	// DuckDB writes a failed statement's error to stderr before it runs the
	// marker, but the copy into errBuf may lag a moment.
	msg := strings.TrimSpace(s.errBuf.take())
	if want < 0 {
		time.Sleep(30 * time.Millisecond)
		msg = strings.TrimSpace(msg + " " + s.errBuf.take())
	}
	for i := 0; msg == "" && len(results) < want && i < 20; i++ {
		time.Sleep(10 * time.Millisecond)
		msg = strings.TrimSpace(s.errBuf.take())
	}
	if msg == "" && len(results) < want {
		msg = "printed nothing for the query"
	}
	if msg != "" {
		if len(msg) > 600 {
			msg = msg[:600]
		}
		return results, &duckError{msg: msg}
	}
	return results, nil
}

func (s *duckSession) died(err error) error {
	s.dead = true
	if msg := strings.TrimSpace(s.errBuf.take()); msg != "" {
		return &duckError{msg: msg}
	}
	return fmt.Errorf("duckdb stopped: %w", err)
}

// run runs one checked query, as duckDB.run does.
func (s *duckSession) run(ctx context.Context, text string) (*model.ResultTable, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := strings.TrimRight(strings.TrimSpace(text), ";")
	res, err := s.send(ctx, "DESCRIBE "+q+";\n"+q+";", 2)
	if err != nil {
		return nil, err
	}
	return duckTable(res[0], res[1])
}

// describe returns DuckDB's description of a query's columns.
func (s *duckSession) describe(ctx context.Context, q string) ([]map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.send(ctx, "DESCRIBE "+q+";", 1)
	if err != nil {
		return nil, err
	}
	return res[0], nil
}

// Close stops duckdb.
func (s *duckSession) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dead = true
	_ = s.in.Close()
	done := make(chan struct{})
	go func() { _ = s.cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		_ = s.cmd.Process.Kill()
		<-done
	}
}
