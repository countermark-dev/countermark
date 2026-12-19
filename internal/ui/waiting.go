// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package ui

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
)

// Waiting shows one slow step while it runs. In a terminal it's a spinner,
// the text and the seconds so far, redrawn every second on one line. In
// plain mode and CI it's the text on one line, printed once, with no
// spinner.
type Waiting struct {
	p     Printer
	text  string
	start time.Time
	now   func() time.Time
	mu    sync.Mutex
	stop  chan struct{}
	done  chan struct{}
	frame int
}

var (
	spinColor = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
	spinPlain = []string{"|", "/", "-", "\\"}
)

// StartWaiting shows text until Stop is called. text is a sentence or two,
// like "Asking the agent a test question. Agents that run code can take 30
// seconds."
func StartWaiting(w io.Writer, m Mode, text string) *Waiting {
	x := &Waiting{p: Printer{w, m}, text: text, start: time.Now(), now: time.Now}
	if !m.Animate {
		x.p.Raw("[....] %s", text)
		return x
	}
	x.stop, x.done = make(chan struct{}), make(chan struct{})
	x.draw()
	go func() {
		defer close(x.done)
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-x.stop:
				return
			case <-t.C:
				x.draw()
			}
		}
	}()
	return x
}

func (x *Waiting) draw() {
	x.mu.Lock()
	defer x.mu.Unlock()
	m := x.p.M
	frames := spinPlain
	if m.Color {
		frames = spinColor
	}
	sym := frames[x.frame%len(frames)]
	x.frame++
	secs := int(x.now().Sub(x.start).Seconds())
	line := fmt.Sprintf("  %s %s %s", m.Blue(sym), x.text, m.Grey(fmt.Sprintf("%ds", secs)))
	// Keep it to one line, so it can be redrawn in place.
	if VisibleLen(line) > m.Width-1 && m.Width > 20 {
		line = fmt.Sprintf("  %s %s %s", m.Blue(sym), Truncate(x.text, m.Width-12), m.Grey(fmt.Sprintf("%ds", secs)))
	}
	fmt.Fprint(x.p.W, "\r\x1b[K"+strings.TrimRight(line, " "))
}

// Stop ends the step and clears its line. It's safe to call more than once.
func (x *Waiting) Stop() {
	if x == nil || x.stop == nil {
		return
	}
	select {
	case <-x.stop:
		return
	default:
	}
	close(x.stop)
	<-x.done
	x.mu.Lock()
	defer x.mu.Unlock()
	fmt.Fprint(x.p.W, "\r\x1b[K")
}
