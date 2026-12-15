package assets

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
)

// Work is one item's result from a pool worker.
type Work[R any] struct {
	Value R
	Err   error
}

// PoolOptions are the optional hooks of RunPool.
type PoolOptions struct {
	// OnDone, when set, is called once per finished item with how many items have finished so
	// far and how many there are. Calls never overlap and done increases by one each time.
	OnDone func(done, total int)
}

// RunPool runs fn for every item on up to workers goroutines and returns one Work per item, in
// input order, whatever order they finish in. workers below 1 is 1.
//
// It stops handing out new items when ctx is done, or when stop(err) reports true for an item's
// error (a rate limit, rejected credentials; stop may be nil). Items already running then finish
// with the same ctx: a stop error does not cancel them, only a cancelled ctx does. Items never
// started have started[i] false and a zero Work.
//
// stopErr is the stop error of the earliest item, in input order, whose error stopped the run;
// else ctx's error when ctx is done; else nil. A panic in fn becomes that item's error
// (INTERNAL) and never crashes the process. opts, when given, adds the hooks of the first one.
func RunPool[T, R any](ctx context.Context, workers int, items []T, fn func(ctx context.Context, i int, item T) (R, error), stop func(error) bool, opts ...PoolOptions) (results []Work[R], started []bool, stopErr error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if workers < 1 {
		workers = 1
	}
	var opt PoolOptions
	if len(opts) > 0 {
		opt = opts[0]
	}
	total := len(items)
	results = make([]Work[R], total)
	started = make([]bool, total)
	stops := make([]bool, total)

	var (
		mu      sync.Mutex
		stopped bool
		done    int
		wg      sync.WaitGroup
	)
	slots := make(chan struct{}, workers)
	for i, item := range items {
		// Wait for a free worker, or for a cancellation.
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
		}
		mu.Lock()
		halt := stopped || ctx.Err() != nil
		if !halt {
			started[i] = true
		}
		mu.Unlock()
		if halt {
			break
		}
		wg.Add(1)
		go func(i int, item T) {
			defer wg.Done()
			v, err := callSafely(ctx, i, item, fn)
			mu.Lock()
			results[i] = Work[R]{Value: v, Err: err}
			if err != nil && stop != nil && stop(err) {
				stops[i] = true
				stopped = true
			}
			done++
			if opt.OnDone != nil {
				opt.OnDone(done, total)
			}
			mu.Unlock()
			// The slot is freed only after a stop is recorded, so no item starts after it.
			<-slots
		}(i, item)
	}
	wg.Wait()

	for i, s := range stops {
		if s {
			return results, started, results[i].Err
		}
	}
	return results, started, ctx.Err()
}

// callSafely runs fn, turning a panic into an INTERNAL error for the item.
func callSafely[T, R any](ctx context.Context, i int, item T, fn func(ctx context.Context, i int, item T) (R, error)) (v R, err error) {
	defer func() {
		if p := recover(); p != nil {
			var zero R
			v = zero
			err = clierr.New(clierr.Internal, fmt.Sprintf("Internal error on item %d: %v.", i+1, p))
		}
	}()
	return fn(ctx, i, item)
}

// Outcomes builds batch items from pool results, one per id in order: item(i, value) for a
// finished item (its ID is ids[i] when item leaves it empty), a failed item with ItemError(err)
// and the extra fields extra(i) for an error, and a failed item with NotAttemptedMessage and
// extra(i) for an item never started. extra may be nil.
//
// An item never started carries the code of stopErr as Stop returns it (RATE_LIMITED,
// AUTH_INVALID, ...), as rm reports a stopped run; CANCELLED for a cancellation; else the code
// of stopErr, or INTERNAL. An item that failed because ctx was cancelled carries CANCELLED.
func Outcomes[R any](ids []string, results []Work[R], started []bool, stopErr error, item func(i int, v R) output.ItemOutcome, extra func(i int) []output.Field) []output.ItemOutcome {
	fields := func(i int) []output.Field {
		if extra == nil {
			return nil
		}
		return extra(i)
	}
	notAttempted := notAttemptedCode(stopErr)
	out := make([]output.ItemOutcome, len(ids))
	for i, id := range ids {
		switch {
		case i >= len(started) || i >= len(results) || !started[i]:
			out[i] = output.ItemOutcome{ID: id, Error: &output.ItemError{Code: string(notAttempted), Message: NotAttemptedMessage, NotAttempted: true}, Fields: fields(i)}
		case results[i].Err != nil:
			out[i] = output.ItemOutcome{ID: id, Error: poolItemError(results[i].Err), Fields: fields(i)}
		default:
			o := item(i, results[i].Value)
			if o.ID == "" {
				o.ID = id
			}
			out[i] = o
		}
	}
	return out
}

// notAttemptedCode is the code of the items a run stopped by err never started.
func notAttemptedCode(err error) clierr.Code {
	if e, ok := Stop(err); ok {
		return e.Code
	}
	if errors.Is(err, context.Canceled) {
		return clierr.Cancelled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return clierr.Timeout
	}
	var e *clierr.Error
	if errors.As(err, &e) && e != nil {
		return e.Code
	}
	return clierr.Internal
}

// poolItemError is ItemError, except that a cancelled context is CANCELLED rather than INTERNAL.
func poolItemError(err error) *output.ItemError {
	var e *clierr.Error
	if !errors.As(err, &e) && errors.Is(err, context.Canceled) {
		return &output.ItemError{Code: string(clierr.Cancelled), Message: "Interrupted."}
	}
	return ItemError(err)
}
