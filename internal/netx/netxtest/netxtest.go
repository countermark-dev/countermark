// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package netxtest drops connections on purpose, for tests.
package netxtest

import (
	"net"
	"net/http"
	"sync"
)

// Dropper wraps a handler and drops the connection of the first Drops
// requests, the way a network that resets connections does: the client
// gets a reset or an EOF and no answer. Later requests reach Next.
type Dropper struct {
	Next  http.Handler
	Drops int
	// Match picks the requests that may be dropped. Nil means all.
	Match func(*http.Request) bool

	mu      sync.Mutex
	dropped int
	seen    int
}

func (d *Dropper) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	match := d.Match == nil || d.Match(r)
	if match {
		d.seen++
	}
	drop := match && d.dropped < d.Drops
	if drop {
		d.dropped++
	}
	d.mu.Unlock()
	if !drop {
		d.Next.ServeHTTP(w, r)
		return
	}
	Drop(w)
}

// Seen is how many matching requests arrived, dropped or not.
func (d *Dropper) Seen() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.seen
}

// Drop closes the connection under w at once, with a reset where the OS
// allows it, so the client never gets an answer.
func Drop(w http.ResponseWriter) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		panic("netxtest: the response writer can't be hijacked")
	}
	conn, _, err := hj.Hijack()
	if err != nil {
		panic(err)
	}
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetLinger(0)
	}
	_ = conn.Close()
}

// Plan drops the connections of the next requests a test picks. Fake
// servers hold one and call Take first in their handler.
type Plan struct {
	mu      sync.Mutex
	left    int
	match   func(*http.Request) bool
	dropped int
}

// Set plans to drop the next n requests that match picks (nil picks all).
func (p *Plan) Set(n int, match func(*http.Request) bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.left, p.match = n, match
}

// Take drops r's connection if the plan says so, and reports whether it
// did. The handler must return at once when it did.
func (p *Plan) Take(w http.ResponseWriter, r *http.Request) bool {
	p.mu.Lock()
	drop := p.left > 0 && (p.match == nil || p.match(r))
	if drop {
		p.left--
		p.dropped++
	}
	p.mu.Unlock()
	if drop {
		Drop(w)
	}
	return drop
}

// Dropped is how many connections were dropped so far.
func (p *Plan) Dropped() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.dropped
}
