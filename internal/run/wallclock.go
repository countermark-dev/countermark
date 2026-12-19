// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package run

import (
	"context"
	"errors"
	"time"
)

// Clock is the wall clock a question's deadline is checked against.
// Tests replace it to act out a computer going to sleep.
type Clock interface {
	// Now is the wall-clock time, without Go's monotonic reading.
	Now() time.Time
	// Tick sends on the channel every d until stop is called.
	Tick(d time.Duration) (c <-chan time.Time, stop func())
}

type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now().Round(0) }

func (systemClock) Tick(d time.Duration) (<-chan time.Time, func()) {
	t := time.NewTicker(d)
	return t.C, t.Stop
}

// checkEvery is how often a question's wall-clock deadline is checked.
const checkEvery = time.Second

// wallTimeout is context.WithTimeout that also holds across sleep. Go's
// timers run on the monotonic clock, which stops while a laptop sleeps, so a
// one-minute timeout can last as long as the nap. A watcher compares the wall
// clock with the deadline every second and ends the context once it has
// passed, within a second of waking. Either way the context's cause is
// context.DeadlineExceeded.
func wallTimeout(parent context.Context, d time.Duration, clock Clock) (context.Context, context.CancelFunc) {
	inner, cancelInner := context.WithCancelCause(parent)
	ctx, cancelTimer := context.WithTimeout(inner, d)
	deadline := clock.Now().Add(d)
	tick, stop := clock.Tick(checkEvery)
	go func() {
		defer stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick:
				if !clock.Now().Before(deadline) {
					cancelInner(context.DeadlineExceeded)
					return
				}
			}
		}
	}()
	return ctx, func() {
		cancelTimer()
		cancelInner(context.Canceled)
	}
}

// timedOut reports whether a question's context ended at its deadline,
// whichever clock noticed first.
func timedOut(ctx context.Context, err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(context.Cause(ctx), context.DeadlineExceeded)
}
