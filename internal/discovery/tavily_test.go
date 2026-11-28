package discovery

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/scheff-of-staff/scheff-forager/internal/contract"
)

func tavilyServer(t *testing.T, seen *[]map[string]any) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tvly-test" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"detail":"bad key"}`))
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		*seen = append(*seen, body)
		q, _ := body["query"].(string)
		w.Header().Set("Content-Type", "application/json")
		switch q {
		case "boom":
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"detail":"rate limited"}`))
		case "q1":
			_, _ = w.Write([]byte(`{"results":[
				{"title":"One","url":"https://a.example/1","content":"snippet one","score":0.9},
				{"title":"Dup","url":"https://a.example/2","content":"","score":0.5},
				{"title":"Bad","url":"ftp://nope","content":"x","score":0.1}]}`))
		case "q2":
			_, _ = w.Write([]byte(`{"results":[
				{"title":"Dup again","url":"https://a.example/2","content":"y","score":0.4},
				{"title":"Three","url":"https://a.example/3","content":"z","score":0.3}]}`))
		default:
			_, _ = w.Write([]byte(`{"results":[]}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestTavily_DiscoverDedupesAndHints(t *testing.T) {
	var seen []map[string]any
	srv := tavilyServer(t, &seen)
	p := NewTavily("tvly-test", 3, "")
	p.BaseURL = srv.URL
	req := contract.GatherRequest{ID: "j", Directive: "d", Queries: []string{"q1", "q2"}, Scope: contract.Scope{TimeWindowDays: 30}}
	got, err := p.Discover(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	var urls []string
	for _, c := range got {
		urls = append(urls, c.URL)
		if c.Provider != "tavily" {
			t.Fatalf("provider = %q", c.Provider)
		}
	}
	if strings.Join(urls, ",") != "https://a.example/1,https://a.example/2,https://a.example/3" {
		t.Fatalf("urls = %v", urls)
	}
	if got[0].Hint != "One — snippet one" || got[1].Hint != "Dup" {
		t.Fatalf("hints = %q / %q", got[0].Hint, got[1].Hint)
	}
	if len(seen) != 2 || seen[0]["max_results"].(float64) != 3 || seen[0]["search_depth"] != "basic" || seen[0]["time_range"] != "month" {
		t.Fatalf("request bodies = %+v", seen)
	}
}

func TestTavily_PartialFailureKeepsResults(t *testing.T) {
	var seen []map[string]any
	srv := tavilyServer(t, &seen)
	p := NewTavily("tvly-test", 5, "basic")
	p.BaseURL = srv.URL
	got, err := p.Discover(context.Background(), contract.GatherRequest{ID: "j", Directive: "d", Queries: []string{"boom", "q2"}})
	if err == nil || !strings.Contains(err.Error(), "HTTP 429") {
		t.Fatalf("err = %v, want 429 recorded", err)
	}
	if len(got) != 2 {
		t.Fatalf("good query results should survive, got %d", len(got))
	}
}

func TestTavily_BadKeyAndNoKey(t *testing.T) {
	var seen []map[string]any
	srv := tavilyServer(t, &seen)
	p := NewTavily("wrong", 5, "basic")
	p.BaseURL = srv.URL
	if _, err := p.Discover(context.Background(), contract.GatherRequest{ID: "j", Directive: "d", Queries: []string{"q1"}}); err == nil || !strings.Contains(err.Error(), "HTTP 401") {
		t.Fatalf("err = %v", err)
	}
	if _, err := NewTavily("", 5, "").Discover(context.Background(), contract.GatherRequest{Queries: []string{"q"}}); err == nil {
		t.Fatal("empty key must error")
	}
}

func TestTavily_NoQueriesIsNoop(t *testing.T) {
	got, err := NewTavily("k", 5, "").Discover(context.Background(), contract.GatherRequest{ID: "j", Directive: "d", Seeds: []string{"https://a"}})
	if got != nil || err != nil {
		t.Fatalf("got (%v, %v)", got, err)
	}
}

func TestTimeRange(t *testing.T) {
	for days, want := range map[int]string{0: "", 1: "day", 5: "week", 30: "month", 400: "year"} {
		if got := timeRange(days); got != want {
			t.Fatalf("timeRange(%d) = %q, want %q", days, got, want)
		}
	}
}
