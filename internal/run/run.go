// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package run asks an agent every question with a pool of workers, a rate
// limit, retries with back-off, a timeout per question and clean stopping.
package run

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/score"
)

// RetryableError marks an error worth retrying, such as HTTP 429 or a 5xx.
type RetryableError struct {
	Err        error
	RetryAfter time.Duration // from a Retry-After header, if any
	Status     int
}

func (e *RetryableError) Error() string { return e.Err.Error() }
func (e *RetryableError) Unwrap() error { return e.Err }

// ErrGaveUp is returned when retries ran out.
var ErrGaveUp = errors.New("gave up after retries")

// GaveUpError says why retries ran out, so the fix can match: a timeout,
// a rate limit, or an agent that keeps failing.
type GaveUpError struct {
	Last     error
	TimedOut bool          // the last try ran past Timeout
	Timeout  time.Duration // the per-question limit
	Status   int           // the last HTTP status, if the agent sent one
}

func (e *GaveUpError) Error() string {
	if e.TimedOut {
		return fmt.Sprintf("%s: the agent didn't answer within %s", ErrGaveUp, e.Timeout)
	}
	return fmt.Sprintf("%s: %s", ErrGaveUp, e.Last)
}

func (e *GaveUpError) Unwrap() []error { return []error{ErrGaveUp, e.Last} }

// Options control asking.
type Options struct {
	Concurrency int
	Timeout     time.Duration // per question
	Retries     int
	// MinInterval is the shortest gap between two questions to the same agent (a rate limit).
	MinInterval time.Duration
	BaseBackoff time.Duration
	MaxBackoff  time.Duration
	Tolerance   score.Tolerance
	// Explain labels the cause of a failure. Nil leaves causes as unknown.
	Explain func(t model.Test, r model.Result) score.Cause
	// Engine, when set, runs a failed answer's own SQL query read-only, to
	// say whether the query or the reply was wrong.
	Engine model.QueryEngine
	// Repeat asks each question this many times, each in its own
	// conversation, and combines the answers (score.Combine). 0 and 1 ask once.
	Repeat int
	// Phrasings also asks up to this many of each test's other phrasings,
	// once each, after the main question, and compares their answers with
	// it (score.CheckPhrasings). 0 asks only the main question. The verdict
	// is always the main question's.
	Phrasings int
	// OnResult is called once per finished question, from the worker
	// goroutines. With Repeat, it's called once all its attempts are in.
	OnResult func(r model.Result)
	// OnAttempt is called after each single answer when Repeat is above 1,
	// from the worker goroutines, so progress can move before a question's
	// last answer is in.
	OnAttempt func()
	// Sleep is replaced in tests.
	Sleep func(ctx context.Context, d time.Duration) error
	// Clock is the wall clock for each question's deadline; nil is the system clock.
	Clock Clock
}

// Defaults fills in zero values.
func (o *Options) Defaults() {
	if o.Concurrency <= 0 {
		o.Concurrency = 4
	}
	if o.Timeout <= 0 {
		o.Timeout = 60 * time.Second
	}
	if o.Retries == 0 {
		o.Retries = 5
	}
	if o.BaseBackoff <= 0 {
		o.BaseBackoff = 2 * time.Second
	}
	if o.MaxBackoff <= 0 {
		o.MaxBackoff = 60 * time.Second
	}
	if o.Tolerance == (score.Tolerance{}) {
		o.Tolerance = score.DefaultTolerance
	}
	if o.Clock == nil {
		o.Clock = systemClock{}
	}
	if o.Sleep == nil {
		o.Sleep = sleepCtx
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Outcome is how a batch of questions ended.
type Outcome struct {
	Results     []model.Result
	Interrupted bool
	// Unreachable is set when the agent kept failing past retries; the run stops early.
	Unreachable error
	Retried     int
}

// Ask asks every test's question. Results come back in test order, without the ones not asked.
// When ctx is cancelled (Ctrl+C) the finished answers are kept and Interrupted is set.
func Ask(ctx context.Context, agent model.AgentClient, tests []model.Test, opt Options) Outcome {
	opt.Defaults()
	results := make([]*model.Result, len(tests))
	jobs := make(chan int)
	var (
		mu          sync.Mutex
		unreachable error
		retried     int
	)
	// stop ends the run early when the agent can't be reached.
	runCtx, stop := context.WithCancel(ctx)
	defer stop()

	limiter := newLimiter(opt.MinInterval)
	var wg sync.WaitGroup
	for w := 0; w < opt.Concurrency; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				t := tests[i]
				res, n, err := askRepeated(runCtx, agent, t, opt, limiter)
				mu.Lock()
				retried += n
				mu.Unlock()
				if err != nil {
					if runCtx.Err() != nil {
						continue // stopped: this one isn't finished
					}
					mu.Lock()
					if unreachable == nil {
						unreachable = err
					}
					mu.Unlock()
					stop()
					continue
				}
				results[i] = &res
				if opt.OnResult != nil {
					opt.OnResult(res)
				}
			}
		}()
	}
feed:
	for i := range tests {
		select {
		case jobs <- i:
		case <-runCtx.Done():
			break feed
		}
	}
	close(jobs)
	wg.Wait()

	out := Outcome{Unreachable: unreachable, Retried: retried, Interrupted: ctx.Err() != nil}
	for _, r := range results {
		if r != nil {
			out.Results = append(out.Results, *r)
		}
	}
	return out
}

// askRepeated asks one question opt.Repeat times, one attempt after
// another, and combines the answers, then asks its other phrasings. An
// error that stops the run stops it here too: a question isn't finished
// until every attempt and phrasing is in.
func askRepeated(ctx context.Context, agent model.AgentClient, t model.Test, opt Options, lim *limiter) (model.Result, int, error) {
	res, retried, err := askMain(ctx, agent, t, opt, lim)
	if err != nil {
		return res, retried, err
	}
	n, err := askPhrasings(ctx, agent, t, &res, opt, lim)
	return res, retried + n, err
}

func askMain(ctx context.Context, agent model.AgentClient, t model.Test, opt Options, lim *limiter) (model.Result, int, error) {
	if opt.Repeat <= 1 {
		return askOne(ctx, agent, t, opt, lim, false)
	}
	attempts := make([]model.Result, 0, opt.Repeat)
	retried := 0
	for k := 0; k < opt.Repeat; k++ {
		res, n, err := askOne(ctx, agent, t, opt, lim, false)
		retried += n
		if err != nil {
			return model.Result{}, retried, err
		}
		attempts = append(attempts, res)
		if opt.OnAttempt != nil {
			opt.OnAttempt()
		}
	}
	return score.Combine(t, attempts, tolFor(t, opt.Tolerance)), retried, nil
}

// PhrasingsToAsk is how many of t's other phrasings a run with --phrasings
// max asks: all of them, up to max.
func PhrasingsToAsk(t model.Test, max int) int {
	n := 0
	for _, p := range t.Phrasings {
		if n == max {
			break
		}
		if strings.TrimSpace(p) != "" {
			n++
		}
	}
	return n
}

// askPhrasings asks up to opt.Phrasings of t's other phrasings, once each,
// and keeps their answers on res, marked where they differ from the main
// question's. A question that got no answer at all isn't asked again in
// other words: there is nothing to compare with.
func askPhrasings(ctx context.Context, agent model.AgentClient, t model.Test, res *model.Result, opt Options, lim *limiter) (int, error) {
	if opt.Phrasings <= 0 || res.Verdict == model.Errored {
		return 0, nil
	}
	var answers []model.PhrasingAnswer
	retried := 0
	for _, q := range t.Phrasings {
		if len(answers) == opt.Phrasings {
			break
		}
		if strings.TrimSpace(q) == "" {
			continue
		}
		pt := t
		pt.Question = q
		r, n, err := askOne(ctx, agent, pt, opt, lim, true)
		retried += n
		if err != nil {
			return retried, err
		}
		answers = append(answers, model.PhrasingAnswer{Question: q, Verdict: r.Verdict, Got: r.Got, GotText: r.GotText, Reply: r.Reply, Error: r.Error})
	}
	res.Phrasings = score.CheckPhrasings(t, *res, answers, tolFor(t, opt.Tolerance))
	return retried, nil
}

// askOne asks one question and judges the answer. A phrasing (other set)
// is only judged: its failures aren't explained and the agent's own query
// isn't run, since its verdict never counts.
func askOne(ctx context.Context, agent model.AgentClient, t model.Test, opt Options, lim *limiter, other bool) (model.Result, int, error) {
	var lastErr error
	lastTimedOut, lastStatus := false, 0
	retries := 0
	for attempt := 0; attempt <= opt.Retries; attempt++ {
		if err := lim.wait(ctx, opt.Sleep); err != nil {
			return model.Result{}, retries, err
		}
		qctx, cancel := wallTimeout(ctx, opt.Timeout, opt.Clock)
		start := time.Now()
		reply, err := agent.Ask(qctx, t.Question)
		took := time.Since(start)
		cancel()
		if err == nil {
			res := score.Judge(t, reply, tolFor(t, opt.Tolerance))
			res.Duration = took
			if other {
				return res, retries, nil
			}
			if res.Verdict == model.Fail && res.Cause == "" && opt.Explain != nil {
				c := opt.Explain(t, res)
				res.Cause, res.CauseAgent, res.CauseRight, res.Diff = c.Key, c.Agent, c.Right, c.Spans
			}
			score.CheckAgentQuery(ctx, opt.Engine, t, &res, tolFor(t, opt.Tolerance))
			return res, retries, nil
		}
		if ctx.Err() != nil {
			return model.Result{}, retries, ctx.Err()
		}
		var re *RetryableError
		expired := timedOut(qctx, err)
		if !errors.As(err, &re) && !expired {
			// Not worth retrying: record it against this test and move on.
			return model.Result{TestID: t.ID, Question: t.Question, Verdict: model.Errored, Error: err.Error(), Duration: took}, retries, nil
		}
		lastErr, lastTimedOut, lastStatus = err, expired, 0
		if re != nil {
			lastStatus = re.Status
		}
		if attempt == opt.Retries {
			break
		}
		retries++
		wait := backoff(attempt, opt.BaseBackoff, opt.MaxBackoff)
		if re != nil && re.RetryAfter > wait {
			wait = re.RetryAfter
		}
		if err := opt.Sleep(ctx, wait); err != nil {
			return model.Result{}, retries, err
		}
	}
	return model.Result{}, retries, &GaveUpError{Last: lastErr, TimedOut: lastTimedOut, Timeout: opt.Timeout, Status: lastStatus}
}

func tolFor(t model.Test, def score.Tolerance) score.Tolerance {
	if t.Tolerance == "" {
		return def
	}
	tol, err := score.ParseTolerance(t.Tolerance)
	if err != nil {
		return def
	}
	return tol
}

// backoff doubles each time, with jitter, capped at max.
func backoff(attempt int, base, max time.Duration) time.Duration {
	d := base << attempt
	if d > max || d <= 0 {
		d = max
	}
	jitter := time.Duration(rand.Int64N(int64(d)/4 + 1))
	return d - d/8 + jitter
}

// limiter spaces out requests by a minimum interval, shared by all workers.
type limiter struct {
	mu   sync.Mutex
	gap  time.Duration
	next time.Time
}

func newLimiter(gap time.Duration) *limiter { return &limiter{gap: gap} }

func (l *limiter) wait(ctx context.Context, sleep func(context.Context, time.Duration) error) error {
	if l.gap <= 0 {
		return ctx.Err()
	}
	l.mu.Lock()
	now := time.Now()
	at := l.next
	if at.Before(now) {
		at = now
	}
	l.next = at.Add(l.gap)
	l.mu.Unlock()
	if d := time.Until(at); d > 0 {
		return sleep(ctx, d)
	}
	return ctx.Err()
}
