package observability

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve a port: %v", err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return addr
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func waitFor(t *testing.T, url string) *http.Response {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		res, err := http.Get(url) //nolint:noctx // a fixed local URL in a test
		if err == nil {
			return res
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("%s never became reachable", url)
	return nil
}

func TestServeMetrics_ExposesTheScrapeEndpointOnItsOwnListener(t *testing.T) {
	// The scrape endpoint must not live on the service's main port: the
	// enricher's main port takes OTLP from customer collectors and faces
	// outward, and queue depths and drop counters are not public data.
	addr := freeAddr(t)
	m := NewMetrics()
	m.SpansDropped.WithLabelValues("queue_full").Inc()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go ServeMetrics(ctx, addr, m, quiet())

	res := waitFor(t, "http://"+addr+"/metrics")
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", res.StatusCode)
	}
	body, _ := io.ReadAll(res.Body)
	if !strings.Contains(string(body), "aicost_enricher_spans_dropped_total") {
		t.Error("the scrape output does not contain the drop counter")
	}
}

func TestServeMetrics_StopsWithTheContext(t *testing.T) {
	addr := freeAddr(t)
	ctx, cancel := context.WithCancel(context.Background())

	done := make(chan struct{})
	go func() { defer close(done); ServeMetrics(ctx, addr, NewMetrics(), quiet()) }()
	waitFor(t, "http://"+addr+"/metrics").Body.Close()

	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("ServeMetrics did not return after its context was cancelled")
	}
}

func TestServeMetrics_EmptyAddressDisablesIt(t *testing.T) {
	done := make(chan struct{})
	go func() { defer close(done); ServeMetrics(context.Background(), "", NewMetrics(), quiet()) }()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("an empty address should return immediately, not block")
	}
}

func TestServeMetrics_BindFailureDoesNotStopTheCaller(t *testing.T) {
	// Losing observability is bad; taking the pipeline down in protest is
	// worse. A port already in use must be logged, not fatal.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer l.Close()

	done := make(chan struct{})
	go func() {
		defer close(done)
		ServeMetrics(context.Background(), l.Addr().String(), NewMetrics(), quiet())
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("ServeMetrics should return after failing to bind, not hang")
	}
}
