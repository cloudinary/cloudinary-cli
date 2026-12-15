package transport

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
)

// connsFor runs workers goroutines that each send rounds requests in turn to a local server
// through client, and returns how many connections the server accepted. Each round is
// deterministic: the server answers no request of a round until all of the round's requests
// have arrived (so each needs a connection of its own), and no worker starts the next round
// before every worker has read its answer to the end and closed it (a response read to EOF has
// put its connection back in the idle pool, or closed it, by the time the read returns).
func connsFor(t *testing.T, client *http.Client, workers, rounds int) int64 {
	t.Helper()
	var accepted int64
	var mu sync.Mutex
	arrived := 0
	gates := make([]chan struct{}, rounds)
	for i := range gates {
		gates[i] = make(chan struct{})
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		round := arrived / workers
		arrived++
		if arrived%workers == 0 {
			close(gates[round])
		}
		mu.Unlock()
		<-gates[round]
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			atomic.AddInt64(&accepted, 1)
		}
	}
	srv.Start()
	defer srv.Close()

	done := make([]sync.WaitGroup, rounds)
	for i := range done {
		done[i].Add(workers)
	}
	var wg sync.WaitGroup
	errs := make(chan error, workers*rounds)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for r := range rounds {
				req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, nil)
				resp, err := client.Do(req)
				if err != nil {
					errs <- err
				} else {
					_, _ = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
				}
				done[r].Done()
				done[r].Wait()
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	return atomic.LoadInt64(&accepted)
}

// N workers sending requests in turn reuse their connections: the client cld uses opens at most
// N, however many requests each sends. Go's default transport (2 idle connections per host)
// opens N for the first round and N-2 more for every round after it, which is what made
// upload_dir -w 30 slower than -w 1 on Windows.
func TestWorkersReuseConnections(t *testing.T) {
	t.Parallel()
	const workers, rounds = 8, 5
	client, err := NewHTTPClient(func(string) string { return "" }, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := connsFor(t, client, workers, rounds); got > workers {
		t.Errorf("cld's client: %d connections for %d workers", got, workers)
	}
	old := &http.Client{Transport: http.DefaultTransport.(*http.Transport).Clone()}
	if got, want := connsFor(t, old, workers, rounds), int64(workers+(rounds-1)*(workers-2)); got != want {
		t.Errorf("the default transport: %d connections, want %d (the test no longer tells the two apart)", got, want)
	}
}

// The client keeps the rest of the default transport's settings: only the proxy and the idle
// connections per host differ.
func TestHTTPClientSettings(t *testing.T) {
	t.Parallel()
	client, err := NewHTTPClient(func(string) string { return "" }, "")
	if err != nil {
		t.Fatal(err)
	}
	rt := client.Transport.(*http.Transport)
	def := http.DefaultTransport.(*http.Transport)
	if rt.MaxIdleConnsPerHost != IdleConnsPerHost || rt.MaxConnsPerHost != 0 || rt.MaxIdleConns < IdleConnsPerHost ||
		rt.IdleConnTimeout != def.IdleConnTimeout || rt.TLSHandshakeTimeout != def.TLSHandshakeTimeout ||
		rt.ForceAttemptHTTP2 != def.ForceAttemptHTTP2 || rt.ExpectContinueTimeout != def.ExpectContinueTimeout {
		t.Errorf("transport %+v", rt)
	}
	if IdleConnsPerHost < 30 {
		t.Errorf("IdleConnsPerHost %d is below the default worker count", IdleConnsPerHost)
	}
}
