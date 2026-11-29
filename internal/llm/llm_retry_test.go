package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fastRetries keeps the test quick: no real waiting between attempts.
func fastRetries(t *testing.T) {
	t.Helper()
	oldAttempts, oldDelay := Attempts, RetryDelay
	Attempts, RetryDelay = 4, time.Millisecond
	t.Cleanup(func() { Attempts, RetryDelay = oldAttempts, oldDelay })
}

func TestPostRetriesTransientStatuses(t *testing.T) {
	fastRetries(t)
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&calls, 1) < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"message":"backend starting"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer srv.Close()

	out, err := post(context.Background(), srv.URL, nil, map[string]any{"model": "m"}, nil)
	if err != nil {
		t.Fatalf("expected success after retries, got %v", err)
	}
	if got := atomic.LoadInt32(&calls); got != 3 {
		t.Fatalf("want 3 attempts, got %d", got)
	}
	if out["choices"] == nil {
		t.Fatalf("response body lost: %#v", out)
	}
}

func TestPostDoesNotRetryRejectedRequest(t *testing.T) {
	fastRetries(t)
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"Invalid request"}}`))
	}))
	defer srv.Close()

	_, err := post(context.Background(), srv.URL, nil, map[string]any{"model": "m", "max_tokens": 8}, nil)
	if err == nil {
		t.Fatal("expected an error")
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("a 400 must not be retried, got %d attempts", got)
	}
	// The message must say what the request looked like: this is the only clue for a provider-side 400.
	if !strings.Contains(err.Error(), "model=m") || !strings.Contains(err.Error(), "HTTP 400") {
		t.Fatalf("error lacks request shape: %v", err)
	}
}

func TestPostHonoursRetryAfter(t *testing.T) {
	fastRetries(t)
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&calls, 1) == 1 {
			w.Header().Set("retry-after", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	if _, err := post(context.Background(), srv.URL, nil, map[string]any{}, nil); err != nil {
		t.Fatalf("expected a retry after 429, got %v", err)
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("want 2 attempts, got %d", got)
	}
}

func TestPostStopsOnCancelledContext(t *testing.T) {
	fastRetries(t)
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := post(ctx, srv.URL, nil, map[string]any{}, nil); err == nil {
		t.Fatal("expected an error for a cancelled context")
	}
	if got := atomic.LoadInt32(&calls); got != 0 {
		t.Fatalf("no attempt should be made on a dead context, got %d", got)
	}
}

func TestPostRetriesMalformedSuccess(t *testing.T) {
	fastRetries(t)
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&calls, 1) == 1 {
			_, _ = w.Write([]byte("<html>gateway</html>")) // proxy page instead of JSON
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	if _, err := post(context.Background(), srv.URL, nil, map[string]any{}, nil); err != nil {
		t.Fatalf("expected a retry on garbage body, got %v", err)
	}
}

// Per-model params must win over the provider's Extra, so a model can lower reasoning effort
// without changing every other model on the same provider.
func TestRequestParamsOverrideProviderExtra(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer srv.Close()
	p := &openai{s: Spec{Kind: "openai", BaseURL: srv.URL, Extra: map[string]any{"max_tokens": 100, "temperature": 0.5}}}
	if _, err := p.Chat(context.Background(), Request{Model: "m", Params: map[string]any{"max_tokens": 200}}); err != nil {
		t.Fatal(err)
	}
	if body["max_tokens"] != float64(200) {
		t.Fatalf("max_tokens=%v, want the per-model 200", body["max_tokens"])
	}
	if body["temperature"] != 0.5 {
		t.Fatalf("temperature=%v, want the provider extra 0.5", body["temperature"])
	}
}

// A reasoning model that runs out of output budget returns an empty content and puts its thinking
// into a separate field; the adapter must keep both the finish reason and the reasoning length.
func TestEmptyContentKeepsFinishReasonAndReasoning(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"length","message":{"content":"","reasoning":"think think think"}}]}`))
	}))
	defer srv.Close()
	p := &openai{s: Spec{Kind: "openai", BaseURL: srv.URL}}
	resp, err := p.Chat(context.Background(), Request{Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Content) != 0 {
		t.Fatalf("content=%v, want empty", resp.Content)
	}
	if resp.Stop != "length" {
		t.Fatalf("stop=%q, want length", resp.Stop)
	}
	if resp.Reasoning != len("think think think") {
		t.Fatalf("reasoning=%d, want %d", resp.Reasoning, len("think think think"))
	}
}

func TestRetryableClassification(t *testing.T) {
	for _, c := range []struct {
		status int
		want   bool
	}{
		{400, false}, {401, false}, {403, false}, {404, false}, {422, false},
		{408, true}, {429, true}, {500, true}, {502, true}, {503, true}, {504, true},
	} {
		if got := retryable(c.status); got != c.want {
			t.Errorf("retryable(%d) = %v, want %v", c.status, got, c.want)
		}
	}
}

func TestBackoffIsCapped(t *testing.T) {
	if got := backoff(MaxRetryDelay); got != MaxRetryDelay {
		t.Fatalf("backoff must cap at %v, got %v", MaxRetryDelay, got)
	}
	if got := backoff(0); got != 0 {
		t.Fatalf("backoff(0) = %v", got)
	}
}
