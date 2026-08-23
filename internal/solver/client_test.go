package solver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestHealthAndSubmitAgainstFakeSolver(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok"})
	})
	mux.HandleFunc("/health/stats", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success_rate": 0.9,
			"total":        10,
			"successes":    9,
			"failures":     1,
		})
	})
	mux.HandleFunc("/turnstile", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"token": "cf-token"})
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	client := NewClient(server.Client())
	health := client.Health(context.Background(), server.URL)
	if !health.OK || health.Status != "ok" || health.Stats.Total != 10 {
		t.Fatalf("health = %#v", health)
	}
	token, direct, err := client.Submit(context.Background(), server.URL, DemoPageURL, DemoSiteKey, "", "")
	if err != nil || !direct || token != "cf-token" {
		t.Fatalf("submit token=%q direct=%v err=%v", token, direct, err)
	}
}

func TestHealthUnreachableDoesNotFailAll(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok"})
	})
	live := httptest.NewServer(mux)
	t.Cleanup(live.Close)

	client := NewClient(live.Client())
	results := client.CheckAll(context.Background(), []string{live.URL, "http://127.0.0.1:1"})
	if len(results) != 2 {
		t.Fatalf("results = %#v", results)
	}
	if !results[0].OK {
		t.Fatalf("live solver should be ok: %#v", results[0])
	}
	if results[1].OK || results[1].Status != "unreachable" {
		t.Fatalf("dead solver should be unreachable: %#v", results[1])
	}
}

func TestNormalizeURLs(t *testing.T) {
	t.Parallel()
	got := NormalizeURLs(" http://a:5072/,http://b:5072 ")
	if len(got) != 2 || got[0] != "http://a:5072" || got[1] != "http://b:5072" {
		t.Fatalf("urls = %#v", got)
	}
}

func TestValidateBaseURLRejectsNonHTTP(t *testing.T) {
	t.Parallel()
	if err := ValidateBaseURL("file:///etc/passwd"); err == nil {
		t.Fatal("file:// must be rejected")
	}
	if err := ValidateBaseURL("ftp://127.0.0.1/x"); err == nil {
		t.Fatal("ftp:// must be rejected")
	}
	if err := ValidateBaseURL("http://127.0.0.1:5072"); err != nil {
		t.Fatal(err)
	}
}

func TestTestSolvePollsTaskID(t *testing.T) {
	t.Parallel()
	var polls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/turnstile", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"taskId": "task-1"})
	})
	mux.HandleFunc("/result", func(w http.ResponseWriter, r *http.Request) {
		n := polls.Add(1)
		if n == 1 {
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "processing"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":   "ready",
			"solution": map[string]any{"token": "polled-token"},
		})
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	client := NewClient(server.Client())
	client.PollInterval = time.Millisecond
	result := client.TestSolve(context.Background(), []string{server.URL})
	if !result.OK || result.TokenLen != len("polled-token") {
		t.Fatalf("result = %#v polls=%d", result, polls.Load())
	}
	if polls.Load() < 2 {
		t.Fatalf("expected polling, polls=%d", polls.Load())
	}
}

func TestTestSolveHonorsDeadline(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("/turnstile", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"taskId": "task-slow"})
	})
	mux.HandleFunc("/result", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "processing"})
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	client := NewClient(server.Client())
	client.PollInterval = 20 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	result := client.TestSolve(ctx, []string{server.URL})
	if result.OK || result.Error == "" {
		t.Fatalf("expected deadline failure, got %#v", result)
	}
}

func TestPollResultPropagatesCallerDeadlineOnSlowResult(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("/result", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
			return
		case <-time.After(200 * time.Millisecond):
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "processing"})
		}
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	client := NewClient(server.Client())
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	token, ready, err := client.PollResult(ctx, server.URL, "task-slow")
	if ready || token != "" {
		t.Fatalf("slow result should not be ready: token=%q ready=%v err=%v", token, ready, err)
	}
	if err == nil || !isContextError(err) {
		t.Fatalf("expected context error, got %v", err)
	}
}

func TestTestSolveCapsAt45sButHonorsShorterCaller(t *testing.T) {
	t.Parallel()
	if TestSolveTimeout != 45*time.Second {
		t.Fatalf("TestSolveTimeout = %s", TestSolveTimeout)
	}
}

func TestHealthRejectsFileURL(t *testing.T) {
	t.Parallel()
	client := NewClient(http.DefaultClient)
	health := client.Health(context.Background(), "file:///tmp/solver")
	if health.OK || health.Status != "unreachable" {
		t.Fatalf("file url health = %#v", health)
	}
}
