package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/scheff-of-staff/scheff-forager/internal/auth"
	"github.com/scheff-of-staff/scheff-forager/internal/contract"
	"github.com/scheff-of-staff/scheff-forager/internal/discovery"
	"github.com/scheff-of-staff/scheff-forager/internal/fetch"
	"github.com/scheff-of-staff/scheff-forager/internal/pipeline"
	"github.com/scheff-of-staff/scheff-forager/internal/registry"
)

const (
	runnerTok = "runner-token-0123456789"
	writerTok = "writer-token-9876543210"
	legacyTok = "legacy-shared-token"
)

// countingProvider records how often it ran.
type countingProvider struct {
	name  string
	mu    sync.Mutex
	calls int
}

func (p *countingProvider) Name() string { return p.name }
func (p *countingProvider) Discover(_ context.Context, req contract.GatherRequest) ([]discovery.Candidate, error) {
	p.mu.Lock()
	p.calls++
	p.mu.Unlock()
	if p.name == "seeds" {
		var out []discovery.Candidate
		for _, s := range req.Seeds {
			out = append(out, discovery.Candidate{URL: s, Provider: "seeds"})
		}
		return out, nil
	}
	return []discovery.Candidate{{URL: "https://search.example/hit", Provider: p.name}}, nil
}

func (p *countingProvider) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

type okFetcher struct{}

func (okFetcher) Name() string { return "http" }
func (okFetcher) Fetch(_ context.Context, url string, _ int64) (*fetch.Result, error) {
	return &fetch.Result{URL: url, FinalURL: url, Via: "direct", Status: 200, MIME: "text/plain", Body: []byte("body")}, nil
}

type harness struct {
	srv    *httptest.Server
	seeds  *countingProvider
	tavily *countingProvider
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	seeds, tavily := &countingProvider{name: "seeds"}, &countingProvider{name: "tavily"}
	set := &registry.Set{
		Providers: []discovery.Provider{seeds, tavily},
		Fetchers:  []fetch.Fetcher{okFetcher{}},
	}
	callers, err := auth.Parse("runner="+runnerTok+",writer="+writerTok, legacyTok, "writer=seeds", false)
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	s := &server{
		cfg:       config{Timeout: 10 * time.Second, MaxRequestBytes: 1 << 20},
		callers:   callers,
		pl:        pipeline.New(set, pipeline.Options{Logger: logger}),
		logger:    logger,
		provNames: []string{"seeds", "tavily"},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /gather", s.gather)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &harness{srv: srv, seeds: seeds, tavily: tavily}
}

func (h *harness) post(t *testing.T, token string, body map[string]any) (int, map[string]any) {
	t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", h.srv.URL+"/gather", strings.NewReader(string(b)))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("X-Forager-Token", token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func gatherBody(providers ...string) map[string]any {
	b := map[string]any{"id": "j1", "directive": "d", "seeds": []string{"https://a.example/x"}, "queries": []string{"q"}}
	if len(providers) > 0 {
		b["providers"] = providers
	}
	return b
}

func TestGatherRejectsMissingOrWrongToken(t *testing.T) {
	h := newHarness(t)
	for _, tok := range []string{"", "nope", runnerTok + "x"} {
		if code, _ := h.post(t, tok, gatherBody()); code != http.StatusUnauthorized {
			t.Errorf("token %q: got %d", tok, code)
		}
	}
	if h.seeds.count()+h.tavily.count() != 0 {
		t.Fatal("a provider ran for an unauthenticated request")
	}
}

func TestWriterLimitedToSeeds(t *testing.T) {
	h := newHarness(t)
	code, out := h.post(t, writerTok, gatherBody("tavily"))
	if code != http.StatusForbidden || !strings.Contains(out["error"].(string), "tavily") {
		t.Fatalf("writer asking for tavily: %d %v", code, out)
	}
	code, _ = h.post(t, writerTok, gatherBody("seeds", "tavily"))
	if code != http.StatusForbidden {
		t.Fatalf("writer asking for seeds+tavily: %d", code)
	}
	if h.tavily.count() != 0 {
		t.Fatal("tavily ran for the writer")
	}
	// No providers named: the writer gets its own set, not "all".
	code, _ = h.post(t, writerTok, gatherBody())
	if code != http.StatusOK || h.seeds.count() != 1 || h.tavily.count() != 0 {
		t.Fatalf("writer default: %d seeds=%d tavily=%d", code, h.seeds.count(), h.tavily.count())
	}
}

func TestRunnerAndLegacyUnrestricted(t *testing.T) {
	h := newHarness(t)
	if code, _ := h.post(t, runnerTok, gatherBody("tavily")); code != http.StatusOK {
		t.Fatalf("runner tavily: %d", code)
	}
	if code, _ := h.post(t, legacyTok, gatherBody()); code != http.StatusOK {
		t.Fatalf("legacy: %d", code)
	}
	if h.tavily.count() != 2 {
		t.Fatalf("tavily calls = %d, want 2", h.tavily.count())
	}
}

func TestCallbackSignedWithCallersToken(t *testing.T) {
	got := make(chan string, 2)
	cb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- r.Header.Get("X-Forager-Token")
	}))
	t.Cleanup(cb.Close)
	h := newHarness(t)
	for _, tok := range []string{runnerTok, writerTok} {
		body := gatherBody()
		body["callback"] = cb.URL
		if code, _ := h.post(t, tok, body); code != http.StatusAccepted {
			t.Fatalf("callback accept: %d", code)
		}
		select {
		case sent := <-got:
			if sent != tok {
				t.Fatalf("callback for one caller signed with another's token")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no callback")
		}
	}
}
