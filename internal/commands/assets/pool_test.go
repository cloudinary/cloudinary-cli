package assets

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
)

func isStop(err error) bool { _, ok := Stop(err); return ok }

func ints(n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = i
	}
	return out
}

func TestRunPoolOrderWhenLaterItemsFinishFirst(t *testing.T) {
	const n = 5
	// Item i waits until item i+1 has finished; the last item finishes first.
	finished := make([]chan struct{}, n)
	for i := range finished {
		finished[i] = make(chan struct{})
	}
	var order []int
	var mu sync.Mutex
	res, started, stopErr := RunPool(context.Background(), n, ints(n), func(_ context.Context, i, item int) (string, error) {
		if i+1 < n {
			<-finished[i+1]
		}
		mu.Lock()
		order = append(order, i)
		mu.Unlock()
		close(finished[i])
		return fmt.Sprintf("v%d", item), nil
	}, isStop)
	if stopErr != nil {
		t.Fatalf("stopErr = %v", stopErr)
	}
	if !slices.Equal(order, []int{4, 3, 2, 1, 0}) {
		t.Fatalf("finish order %v, want reversed", order)
	}
	for i, w := range res {
		if !started[i] || w.Err != nil || w.Value != fmt.Sprintf("v%d", i) {
			t.Fatalf("item %d: %+v started=%v", i, w, started[i])
		}
	}
}

func TestRunPoolWorkerLimit(t *testing.T) {
	for _, tc := range []struct{ workers, want int }{{3, 3}, {1, 1}, {0, 1}, {-4, 1}} {
		t.Run(fmt.Sprint(tc.workers), func(t *testing.T) {
			var running, peak atomic.Int32
			const n = 12
			// The first tc.want items each wait until tc.want are running at once, so the peak
			// is reached for certain; later items run freely.
			full := make(chan struct{})
			var arrived atomic.Int32
			_, _, err := RunPool(context.Background(), tc.workers, ints(n), func(_ context.Context, i, _ int) (int, error) {
				r := running.Add(1)
				for {
					p := peak.Load()
					if r <= p || peak.CompareAndSwap(p, r) {
						break
					}
				}
				if i < tc.want {
					if arrived.Add(1) == int32(tc.want) {
						close(full)
					}
					<-full
				}
				running.Add(-1)
				return i, nil
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := peak.Load(); got != int32(tc.want) {
				t.Fatalf("peak running = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestRunPoolStopOnItem(t *testing.T) {
	const n, workers, k = 10, 3, 1
	rate := clierr.New(clierr.RateLimited, "Too many requests.")
	release := make(chan struct{})
	var calls atomic.Int32
	inFlightStarted := make(chan struct{}, workers)
	res, started, stopErr := RunPool(context.Background(), workers, ints(n), func(_ context.Context, i, _ int) (int, error) {
		calls.Add(1)
		if i == k {
			// Wait until the other first items are running, then stop the run.
			for range workers - 1 {
				<-inFlightStarted
			}
			return 0, rate
		}
		inFlightStarted <- struct{}{}
		<-release // in-flight items finish only after the stop was recorded
		return i, nil
	}, func(err error) bool {
		ok := isStop(err)
		if ok {
			close(release)
		}
		return ok
	})
	if stopErr != rate {
		t.Fatalf("stopErr = %v, want the rate limit", stopErr)
	}
	if calls.Load() != workers {
		t.Fatalf("%d items started, want %d", calls.Load(), workers)
	}
	for i := range n {
		want := i < workers
		if started[i] != want {
			t.Fatalf("started[%d] = %v, want %v", i, started[i], want)
		}
	}
	if res[0].Value != 0 || res[0].Err != nil || res[2].Value != 2 || res[2].Err != nil {
		t.Fatalf("in-flight items did not complete: %+v", res[:3])
	}
	if res[k].Err != rate {
		t.Fatalf("item %d err = %v", k, res[k].Err)
	}
}

func TestRunPoolEarlierStopWins(t *testing.T) {
	first := clierr.New(clierr.AuthInvalid, "Bad key.")
	second := clierr.New(clierr.RateLimited, "Slow down.")
	// Item 1's stop error is seen first (item 0 waits for it); item 0's still wins, being earlier.
	oneDone := make(chan struct{})
	_, _, stopErr := RunPool(context.Background(), 2, ints(2), func(_ context.Context, i, _ int) (int, error) {
		if i == 0 {
			<-oneDone
			return 0, first
		}
		defer close(oneDone)
		return 0, second
	}, isStop)
	if stopErr != first {
		t.Fatalf("stopErr = %v, want the earlier item's", stopErr)
	}
}

func TestRunPoolCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const n = 6
	res, started, stopErr := RunPool(ctx, 2, ints(n), func(c context.Context, i, _ int) (int, error) {
		if i == 1 {
			cancel()
		}
		if i <= 1 {
			<-c.Done() // both running items see the cancellation through their context
			return 0, c.Err()
		}
		return i, nil
	}, isStop)
	if !errors.Is(stopErr, context.Canceled) {
		t.Fatalf("stopErr = %v", stopErr)
	}
	if !started[0] || !started[1] {
		t.Fatal("first items not started")
	}
	for i := 2; i < n; i++ {
		if started[i] {
			t.Fatalf("item %d started after the cancellation", i)
		}
	}
	if !errors.Is(res[0].Err, context.Canceled) {
		t.Fatalf("item 0 err = %v", res[0].Err)
	}
}

func TestRunPoolPanic(t *testing.T) {
	res, started, stopErr := RunPool(context.Background(), 2, ints(3), func(_ context.Context, i, _ int) (int, error) {
		if i == 1 {
			panic("boom")
		}
		return i, nil
	}, isStop)
	if stopErr != nil {
		t.Fatalf("stopErr = %v", stopErr)
	}
	var e *clierr.Error
	if !errors.As(res[1].Err, &e) || e.Code != clierr.Internal {
		t.Fatalf("panic item err = %v", res[1].Err)
	}
	if !started[2] || res[2].Value != 2 {
		t.Fatal("a panic stopped the run")
	}
}

func TestRunPoolEmpty(t *testing.T) {
	called := false
	res, started, err := RunPool(context.Background(), 4, []string{}, func(context.Context, int, string) (int, error) {
		called = true
		return 0, nil
	}, nil, PoolOptions{OnDone: func(int, int) { called = true }})
	if called || len(res) != 0 || len(started) != 0 || err != nil {
		t.Fatalf("empty input: res=%v started=%v err=%v called=%v", res, started, err, called)
	}
}

func TestRunPoolOnDone(t *testing.T) {
	const n = 20
	var dones []int
	var inCall atomic.Int32
	_, _, err := RunPool(context.Background(), 8, ints(n), func(_ context.Context, i, _ int) (int, error) {
		return i, nil
	}, nil, PoolOptions{OnDone: func(done, total int) {
		if inCall.Add(1) != 1 {
			t.Error("OnDone called concurrently")
		}
		if total != n {
			t.Errorf("total = %d", total)
		}
		dones = append(dones, done)
		inCall.Add(-1)
	}})
	if err != nil {
		t.Fatal(err)
	}
	if want := ints(n + 1)[1:]; !slices.Equal(dones, want) {
		t.Fatalf("dones = %v", dones)
	}
}

func TestOutcomes(t *testing.T) {
	rate := clierr.New(clierr.RateLimited, "Too many requests.")
	ids := []string{"a", "b", "c", "d"}
	results := []Work[string]{{Value: "ok-a"}, {Err: clierr.New(clierr.NotFound, "Not found.")}, {Err: rate}, {}}
	started := []bool{true, true, true, false}
	extra := func(i int) []output.Field { return []output.Field{{Name: "path", Value: fmt.Sprint("p", i)}} }
	got := Outcomes(ids, results, started, rate, func(i int, v string) output.ItemOutcome {
		return output.ItemOutcome{OK: true, Fields: []output.Field{{Name: "path", Value: v}}}
	}, extra)
	if len(got) != 4 {
		t.Fatalf("len %d", len(got))
	}
	if got[0].ID != "a" || !got[0].OK || got[0].Fields[0].Value != "ok-a" {
		t.Fatalf("a: %+v", got[0])
	}
	if got[1].ID != "b" || got[1].OK || got[1].Error.Code != "NOT_FOUND" || got[1].Fields[0].Value != "p1" {
		t.Fatalf("b: %+v", got[1])
	}
	if got[2].Error.Code != "RATE_LIMITED" {
		t.Fatalf("c: %+v", got[2])
	}
	if got[3].ID != "d" || got[3].Error == nil || got[3].Error.Code != "RATE_LIMITED" ||
		got[3].Error.Message != NotAttemptedMessage || !got[3].Error.NotAttempted || got[2].Error.NotAttempted || got[3].Fields[0].Value != "p3" {
		t.Fatalf("d: %+v", got[3])
	}
}

func TestOutcomesCancelled(t *testing.T) {
	got := Outcomes([]string{"a", "b"}, []Work[int]{{Err: context.Canceled}, {}}, []bool{true, false},
		context.Canceled, func(int, int) output.ItemOutcome { return output.ItemOutcome{OK: true} }, nil)
	if got[0].Error.Code != "CANCELLED" || got[1].Error.Code != "CANCELLED" || got[1].Error.Message != NotAttemptedMessage {
		t.Fatalf("%+v %+v", got[0].Error, got[1].Error)
	}
	if got[0].Fields != nil {
		t.Fatal("nil extra added fields")
	}
}

func TestOutcomesAuthStopCarriesStopCode(t *testing.T) {
	auth := clierr.New(clierr.AuthInvalid, "Rejected.")
	got := Outcomes([]string{"a", "b"}, []Work[int]{{Err: auth}, {}}, []bool{true, false}, auth,
		func(int, int) output.ItemOutcome { return output.ItemOutcome{OK: true} }, nil)
	if got[1].Error.Code != "AUTH_INVALID" {
		t.Fatalf("%+v", got[1].Error)
	}
}
