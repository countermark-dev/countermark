// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package run

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/countermark-dev/countermark/internal/model"
)

// fakeClock is a wall clock the test moves by hand, with a tick it sends.
type fakeClock struct {
	mu   sync.Mutex
	now  time.Time
	tick chan time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 12, 10, 18, 0, 0, 0, time.UTC), tick: make(chan time.Time)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Tick(time.Duration) (<-chan time.Time, func()) { return c.tick, func() {} }

// sleep moves the wall clock on without any time passing for Go's timers,
// as when a laptop sleeps.
func (c *fakeClock) sleep(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func TestWallTimeoutAcrossSleep(t *testing.T) {
	clock := newFakeClock()
	ctx, cancel := wallTimeout(context.Background(), 2*time.Minute, clock)
	defer cancel()

	// Awake, a minute in: the deadline hasn't passed.
	clock.sleep(time.Minute)
	clock.tick <- clock.Now()
	select {
	case <-ctx.Done():
		t.Fatal("ended before its deadline")
	case <-time.After(50 * time.Millisecond):
	}

	// The laptop sleeps for 51 minutes. Go's two-minute timer hasn't fired;
	// the first check after waking ends the question.
	clock.sleep(51 * time.Minute)
	clock.tick <- clock.Now()
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("still waiting after the wall-clock deadline passed")
	}
	if !timedOut(ctx, ctx.Err()) {
		t.Errorf("ended with %v (cause %v), want a timeout", ctx.Err(), context.Cause(ctx))
	}
}

func TestCancelIsNotATimeout(t *testing.T) {
	ctx, cancel := wallTimeout(context.Background(), time.Hour, newFakeClock())
	cancel()
	if timedOut(ctx, ctx.Err()) {
		t.Error("a cancelled question counted as a timeout")
	}
}

// hangOnce blocks on its first question until the question's context ends,
// like a request that stalls while the computer sleeps, then answers.
type hangOnce struct {
	agent
	started chan struct{}
}

func (h *hangOnce) Ask(ctx context.Context, q string) (*model.Reply, error) {
	if h.calls.Add(1) == 1 {
		close(h.started)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return &model.Reply{Text: "It was 10."}, nil
}

// A question that hangs while the laptop sleeps ends as a timeout when it
// wakes, and is asked again.
func TestQuestionHangingAcrossSleepIsRetried(t *testing.T) {
	clock := newFakeClock()
	a := &hangOnce{started: make(chan struct{})}
	done := make(chan Outcome)
	go func() {
		done <- Ask(context.Background(), a, tests(1), Options{Concurrency: 1, Sleep: noSleep, Clock: clock, Timeout: 2 * time.Minute})
	}()
	<-a.started
	clock.sleep(51 * time.Minute)
	select {
	case clock.tick <- clock.Now():
	case <-time.After(time.Second):
		t.Fatal("nothing checks the wall clock: the question would wait out the whole sleep")
	}
	select {
	case o := <-done:
		if len(o.Results) != 1 || o.Results[0].Verdict != model.Pass || o.Retried != 1 {
			t.Errorf("outcome %+v", o)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the hung question never ended")
	}
}
