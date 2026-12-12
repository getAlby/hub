package greenlight

import (
	"context"
	"fmt"
	"math/rand/v2"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/getAlby/hub/logger"
)

// Background service lifecycle, mirroring the LDK backend's principles:
//   - every goroutine is tied to the service context and tracked in a
//     WaitGroup, so Shutdown can wait for it (no leaks, no writes or event
//     publishes after Shutdown returns);
//   - a panic in one loop is logged and the loop restarted after a backoff
//     instead of taking the whole hub down (the hosted node is third-party
//     input; LDK's equivalent is the Rust node isolating its own threads);
//   - reconnect loops use capped exponential backoff with jitter, reset on
//     success, instead of a fixed delay.

const (
	shutdownWaitTimeout = 10 * time.Second
	maxReconnectBackoff = 2 * time.Minute
)

// goBackground runs fn until it returns normally or ctx is cancelled.
func (g *GreenlightService) goBackground(ctx context.Context, name string, fn func(context.Context)) {
	g.bg.Add(1)
	go func() {
		defer g.bg.Done()
		b := newBackoff(time.Second, maxReconnectBackoff)
		for {
			if runRecovered(name, func() { fn(ctx) }) {
				return // normal return (ctx done or loop finished)
			}
			if !sleepOrDone(ctx, b.next()) {
				return
			}
		}
	}()
}

// runRecovered runs f and reports false if it panicked.
func runRecovered(name string, f func()) (ok bool) {
	defer func() {
		if r := recover(); r != nil {
			logger.Logger.WithField("service", name).WithField("panic", fmt.Sprint(r)).
				WithField("stack", string(debug.Stack())).Error("greenlight background service panicked; restarting it")
			ok = false
		}
	}()
	f()
	return true
}

func waitGroupTimeout(wg *sync.WaitGroup, d time.Duration) bool {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

// backoff is a capped exponential backoff with +/-25% jitter.
type backoff struct {
	base, max, cur time.Duration
}

func newBackoff(base, max time.Duration) *backoff {
	if base <= 0 {
		base = time.Second
	}
	if max < base {
		max = base
	}
	return &backoff{base: base, max: max}
}

func (b *backoff) next() time.Duration {
	if b.cur == 0 {
		b.cur = b.base
	} else {
		b.cur *= 2
		if b.cur > b.max {
			b.cur = b.max
		}
	}
	jitter := time.Duration(rand.Int64N(int64(b.cur)/2+1)) - b.cur/4 // #nosec G404 -- jitter only
	d := b.cur + jitter
	if d <= 0 {
		d = b.base
	}
	return d
}

func (b *backoff) reset() { b.cur = 0 }

// isWaitTimeout reports the normal end of a waitanyinvoice long-poll (CLN
// error 904 "Timed out"): not a failure, the pump re-polls immediately.
func isWaitTimeout(err error) bool {
	if err == nil {
		return false
	}
	m := strings.ToLower(err.Error())
	return strings.Contains(m, "timed out") || strings.Contains(m, "code 904") || strings.Contains(m, "code: some(904)")
}
