// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package proxy

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"unheaded/services/gateway/config"
)

func sweepProxy(cfg *config.RouteConfig, cb *CircuitBreaker, backends ...string) *ReverseProxy {
	cfg.Name, cfg.Timeout, cfg.Backends = "r", 10*time.Second, backends
	return NewReverseProxy(cfg, testLogger(), nil, NewLoadBalancer(cfg.LoadBalancer, backends, testLogger()), cb)
}

// A backend that breaks off in the middle of its answer: the client sees a
// broken answer, not a second one glued to the first, and the request is not
// sent again.
func TestSweepBrokenAnswerIsNotRepeated(t *testing.T) {
	var asked atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		w.Header().Set("Content-Length", "100")
		_, _ = io.WriteString(w, "half")
	}))
	defer backend.Close()
	front := httptest.NewServer(sweepProxy(&config.RouteConfig{RetryCount: 2}, nil, backend.URL))
	defer front.Close()
	resp, err := http.Get(front.URL)
	if err == nil {
		b, rerr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if rerr == nil {
			t.Errorf("half an answer read as a whole one: %q", b)
		}
		if strings.Contains(string(b), "proxy_error") {
			t.Errorf("a second answer inside the first: %q", b)
		}
	}
	if n := asked.Load(); n != 1 {
		t.Errorf("the backend was asked %d times", n)
	}
}

// A request that changes something is sent once.
func TestSweepPostIsSentOnce(t *testing.T) {
	var asked atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		asked.Add(1)
		panic(http.ErrAbortHandler)
	}))
	defer backend.Close()
	for method, want := range map[string]int32{http.MethodPost: 1, http.MethodGet: 3} {
		asked.Store(0)
		p := sweepProxy(&config.RouteConfig{RetryCount: 2}, nil, backend.URL)
		p.transport.(*http.Transport).DisableKeepAlives = true // net/http itself repeats a GET on a used connection
		w := httptest.NewRecorder()
		p.ServeHTTP(w, httptest.NewRequest(method, "/", nil))
		if w.Code != http.StatusBadGateway || asked.Load() != want {
			t.Errorf("%s: status %d, asked %d times, want %d", method, w.Code, asked.Load(), want)
		}
	}
}

// A client that hangs up says nothing of the backend.
func TestSweepClientGoneBlamesNobody(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer backend.Close()
	cb := NewCircuitBreaker(&config.CircuitConfig{Enabled: true, FailureThreshold: 1, SuccessThreshold: 1, Timeout: time.Hour, HalfOpenRequests: 1}, testLogger())
	p := sweepProxy(&config.RouteConfig{RetryCount: 2, HealthCheckURL: "/health"}, cb, backend.URL)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx))
	if len(p.loadBalancer.GetHealthy()) != 1 {
		t.Error("the backend is marked unhealthy")
	}
	if cb.State() != CircuitClosed {
		t.Error("the breaker is", cb.State())
	}
}

// Without a health check nothing makes a backend healthy again, so a failure
// must not take it out for good.
func TestSweepNoHealthCheckKeepsTheBackend(t *testing.T) {
	for url, want := range map[string]int{"": 1, "/health": 0} {
		p := sweepProxy(&config.RouteConfig{HealthCheckURL: url}, nil, "http://127.0.0.1:1")
		p.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
		if n := len(p.loadBalancer.GetHealthy()); n != want {
			t.Errorf("health check %q: %d healthy after a failure, want %d", url, n, want)
		}
	}
}

func TestSweepConnectionsAreReleased(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer backend.Close()
	p := sweepProxy(&config.RouteConfig{LoadBalancer: "least_conn"}, nil, backend.URL)
	for range 3 {
		p.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	}
	if n := p.loadBalancer.(*LeastConnectionsLoadBalancer).backends[backend.URL].Connections; n != 0 {
		t.Errorf("%d connections counted with none open", n)
	}
}

func TestSweepRandomBalancerIsSafe(t *testing.T) {
	lb := NewLoadBalancer("random", []string{"a", "b", "c"}, testLogger())
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 200 {
				_, _ = lb.Next()
			}
		})
	}
	wg.Wait()
}

// A half-open breaker's places come back: from a success short of the
// threshold, and from a request that said nothing.
func TestSweepHalfOpenIsNotForEver(t *testing.T) {
	half := func() *CircuitBreaker {
		cb := NewCircuitBreaker(&config.CircuitConfig{Enabled: true, FailureThreshold: 1, SuccessThreshold: 2, Timeout: 0, HalfOpenRequests: 1}, testLogger())
		cb.RecordFailure()
		cb.lastStateChange = cb.lastStateChange.Add(-time.Second)
		if !cb.Allow() || cb.State() != CircuitHalfOpen {
			t.Fatal("not half open")
		}
		if cb.Allow() {
			t.Fatal("two requests in one place")
		}
		return cb
	}
	cb := half()
	cb.RecordSuccess()
	if !cb.Allow() {
		t.Error("no second trial after a success")
	}
	cb.RecordSuccess()
	if cb.State() != CircuitClosed {
		t.Error("two successes, and the breaker is", cb.State())
	}
	cb = half()
	cb.RecordCanceled()
	if !cb.Allow() {
		t.Error("no trial after one that said nothing")
	}
}

// A repeated request goes to the next backend, not to the one that failed.
func TestRetryTakesTheNextBackend(t *testing.T) {
	good := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer good.Close()
	p := sweepProxy(&config.RouteConfig{RetryCount: 1}, nil, "http://127.0.0.1:1", good.URL)
	for i := range 2 { // one of the two starts at the backend that is down
		w := httptest.NewRecorder()
		p.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
		if w.Code != http.StatusOK {
			t.Errorf("request %d: %d with a good backend there", i+1, w.Code)
		}
	}
}

// What the backends do decides the breaker: failures in a row open it, and a
// success between them starts the count again.
func TestBackendsDecideTheBreaker(t *testing.T) {
	var down atomic.Bool
	backend := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		if down.Load() {
			panic(http.ErrAbortHandler)
		}
	}))
	defer backend.Close()
	cb := NewCircuitBreaker(&config.CircuitConfig{Enabled: true, FailureThreshold: 2, SuccessThreshold: 1, Timeout: time.Hour, HalfOpenRequests: 1}, testLogger())
	p := sweepProxy(&config.RouteConfig{}, cb, backend.URL)
	for i, step := range []struct {
		down bool
		want CircuitState
	}{{true, CircuitClosed}, {false, CircuitClosed}, {true, CircuitClosed}, {true, CircuitOpen}} {
		down.Store(step.down)
		p.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", nil))
		if got := cb.State(); got != step.want {
			t.Fatalf("after request %d the breaker is %v, want %v", i+1, got, step.want)
		}
	}
}

// A backend that begins its answer and then hangs holds the request for the
// route's timeout, no longer.
func TestTimeoutCoversTheWholeAnswer(t *testing.T) {
	release := make(chan struct{})
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "half")
		_ = http.NewResponseController(w).Flush()
		<-release
	}))
	defer backend.Close()
	defer close(release)
	p := sweepProxy(&config.RouteConfig{}, nil, backend.URL)
	p.cfg.Timeout = 200 * time.Millisecond
	ended := make(chan any, 1)
	go func() {
		defer func() { ended <- recover() }()
		p.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	}()
	select {
	case v := <-ended:
		if v != http.ErrAbortHandler {
			t.Errorf("ended with %v, want a broken-off answer", v)
		}
	case <-time.After(20 * time.Second):
		t.Error("the request still waits for the backend")
	}
}

// A backend that answers its health check with an error, or not at all, is
// taken out.
func TestHealthCheckTakesABackendOut(t *testing.T) {
	release := make(chan struct{})
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hangs" {
			<-release
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer backend.Close()
	defer close(release)
	for path, timeout := range map[string]time.Duration{"/error": 10 * time.Second, "/hangs": 100 * time.Millisecond} {
		lb := NewRoundRobinLoadBalancer([]string{backend.URL}, testLogger())
		done := make(chan struct{})
		go func() {
			defer close(done)
			NewHealthChecker(time.Hour, timeout, testLogger()).checkBackend("r", backend.URL, path, lb)
		}()
		select {
		case <-done:
			if n := len(lb.GetHealthy()); n != 0 {
				t.Errorf("%s: the backend is still in use", path)
			}
		case <-time.After(20 * time.Second):
			t.Errorf("%s: the check has no end", path)
		}
	}
}
