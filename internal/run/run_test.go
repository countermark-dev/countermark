// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package run

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/countermark-dev/countermark/internal/model"
)

// agent answers "It was <n>." where n is the question number, with hooks for failures.
type agent struct {
	calls  atomic.Int32
	before func(n int32, q string) error
}

func (a *agent) Describe(context.Context) (*model.AgentInfo, error) {
	return &model.AgentInfo{Name: "fake"}, nil
}

func (a *agent) Ask(ctx context.Context, q string) (*model.Reply, error) {
	n := a.calls.Add(1)
	if a.before != nil {
		if err := a.before(n, q); err != nil {
			return nil, err
		}
	}
	var i int
	fmt.Sscanf(q, "Question %d", &i)
	return &model.Reply{Text: fmt.Sprintf("It was %d.", i*10)}, nil
}

func tests(n int) []model.Test {
	var out []model.Test
	for i := 1; i <= n; i++ {
		out = append(out, model.Test{ID: fmt.Sprintf("t-%04d", i), Grade: model.GradeA, Question: fmt.Sprintf("Question %d", i),
			Unit: model.UnitNumber, Expected: model.NumAnswer(float64(i * 10))})
	}
	return out
}

var noSleep = func(ctx context.Context, d time.Duration) error { return ctx.Err() }

func TestAskInOrder(t *testing.T) {
	var seen atomic.Int32
	o := Ask(context.Background(), &agent{}, tests(20), Options{Concurrency: 5, Sleep: noSleep, OnResult: func(model.Result) { seen.Add(1) }})
	if len(o.Results) != 20 || o.Interrupted || o.Unreachable != nil || seen.Load() != 20 {
		t.Fatalf("outcome: %d results, %+v", len(o.Results), o)
	}
	for i, r := range o.Results {
		if r.TestID != fmt.Sprintf("t-%04d", i+1) || r.Verdict != model.Pass {
			t.Errorf("result %d: %s %s", i, r.TestID, r.Verdict)
		}
	}
}

func TestRetriesThenSucceeds(t *testing.T) {
	a := &agent{before: func(n int32, q string) error {
		if n <= 2 {
			return &RetryableError{Err: errors.New("429 Too Many Requests"), Status: 429, RetryAfter: time.Second}
		}
		return nil
	}}
	var waits []time.Duration
	var mu sync.Mutex
	sleep := func(ctx context.Context, d time.Duration) error {
		mu.Lock()
		waits = append(waits, d)
		mu.Unlock()
		return nil
	}
	o := Ask(context.Background(), a, tests(1), Options{Concurrency: 1, Sleep: sleep, BaseBackoff: 10 * time.Millisecond})
	if len(o.Results) != 1 || o.Results[0].Verdict != model.Pass || o.Retried != 2 {
		t.Fatalf("outcome %+v", o)
	}
	for _, w := range waits {
		if w < time.Second {
			t.Errorf("waited %v, less than Retry-After", w)
		}
	}
}

func TestGivesUp(t *testing.T) {
	a := &agent{before: func(int32, string) error { return &RetryableError{Err: errors.New("503"), Status: 503} }}
	o := Ask(context.Background(), a, tests(10), Options{Concurrency: 2, Retries: 3, Sleep: noSleep})
	var g *GaveUpError
	if o.Unreachable == nil || !errors.Is(o.Unreachable, ErrGaveUp) || !errors.As(o.Unreachable, &g) || g.Status != 503 || g.TimedOut {
		t.Fatalf("unreachable = %v", o.Unreachable)
	}
	if n := a.calls.Load(); n > 2*4 {
		t.Errorf("kept asking after giving up: %d calls", n)
	}
}

func TestOtherErrorsAreRecorded(t *testing.T) {
	a := &agent{before: func(n int32, q string) error {
		if q == "Question 2" {
			return errors.New("agent says no")
		}
		return nil
	}}
	o := Ask(context.Background(), a, tests(3), Options{Concurrency: 1, Sleep: noSleep})
	if len(o.Results) != 3 || o.Results[1].Verdict != model.Errored || o.Results[1].Error != "agent says no" {
		t.Errorf("results %+v", o.Results)
	}
}

func TestInterruptKeepsFinished(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	a := &agent{before: func(n int32, q string) error {
		if n == 5 {
			cancel()
		}
		if n >= 5 {
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}}
	o := Ask(ctx, a, tests(50), Options{Concurrency: 1, Sleep: noSleep})
	if !o.Interrupted || o.Unreachable != nil {
		t.Fatalf("outcome %+v", o)
	}
	if len(o.Results) != 4 {
		t.Errorf("%d results kept, want the 4 finished", len(o.Results))
	}
}

func TestTimeoutIsRetried(t *testing.T) {
	a := &agent{before: func(n int32, q string) error {
		if n == 1 {
			return context.DeadlineExceeded
		}
		return nil
	}}
	o := Ask(context.Background(), a, tests(1), Options{Concurrency: 1, Sleep: noSleep})
	if len(o.Results) != 1 || o.Results[0].Verdict != model.Pass || o.Retried != 1 {
		t.Errorf("outcome %+v", o)
	}
}

func TestRateLimit(t *testing.T) {
	var mu sync.Mutex
	var total time.Duration
	sleep := func(ctx context.Context, d time.Duration) error {
		mu.Lock()
		total += d
		mu.Unlock()
		return nil
	}
	Ask(context.Background(), &agent{}, tests(5), Options{Concurrency: 5, MinInterval: time.Second, Sleep: sleep})
	// Five questions one second apart: the last waits about 4 seconds, 10 in all.
	if total < 9*time.Second {
		t.Errorf("waited %v in all, want about 10s", total)
	}
}

func TestBackoff(t *testing.T) {
	for attempt := 0; attempt < 10; attempt++ {
		d := backoff(attempt, time.Second, 30*time.Second)
		if d <= 0 || d > 30*time.Second*9/8 {
			t.Errorf("backoff(%d) = %v", attempt, d)
		}
	}
	if backoff(3, time.Second, time.Minute) < 7*time.Second {
		t.Error("backoff doesn't grow")
	}
}

// flipper answers right, except that the second time it's asked an
// even-numbered question it answers wrong on purpose.
type flipper struct {
	mu   sync.Mutex
	seen map[string]int
}

func (f *flipper) Describe(context.Context) (*model.AgentInfo, error) {
	return &model.AgentInfo{Name: "flipper"}, nil
}

func (f *flipper) Ask(ctx context.Context, q string) (*model.Reply, error) {
	f.mu.Lock()
	f.seen[q]++
	k := f.seen[q]
	f.mu.Unlock()
	var i int
	fmt.Sscanf(q, "Question %d", &i)
	if i%2 == 0 && k == 2 {
		return &model.Reply{Text: fmt.Sprintf("It was %d.", i*10+7)}, nil
	}
	return &model.Reply{Text: fmt.Sprintf("It was %d.", i*10)}, nil
}

func TestRepeatFindsFlips(t *testing.T) {
	f := &flipper{seen: map[string]int{}}
	o := Ask(context.Background(), f, tests(6), Options{Concurrency: 3, Repeat: 3, Sleep: noSleep})
	if len(o.Results) != 6 {
		t.Fatalf("%d results", len(o.Results))
	}
	for q, n := range f.seen {
		if n != 3 {
			t.Errorf("%s asked %d times, want 3", q, n)
		}
	}
	for i, r := range o.Results {
		even := (i+1)%2 == 0
		if len(r.Attempts) != 3 {
			t.Fatalf("%s: %d attempts", r.TestID, len(r.Attempts))
		}
		switch {
		case even && (r.Verdict != model.Fail || !r.Flipped() || r.Attempts[1].Verdict != model.Fail || r.Attempts[0].Verdict != model.Pass):
			t.Errorf("%s should fail with a flip: %s, %d answers", r.TestID, r.Verdict, r.Answers)
		case !even && (r.Verdict != model.Pass || r.Flipped()):
			t.Errorf("%s should pass every time: %s, %d answers", r.TestID, r.Verdict, r.Answers)
		}
	}
	// Asked once, the same agent looks perfect.
	once := Ask(context.Background(), &flipper{seen: map[string]int{}}, tests(6), Options{Concurrency: 3, Sleep: noSleep})
	for _, r := range once.Results {
		if r.Verdict != model.Pass || len(r.Attempts) != 0 {
			t.Errorf("asked once: %s %s %d attempts", r.TestID, r.Verdict, len(r.Attempts))
		}
	}
}
