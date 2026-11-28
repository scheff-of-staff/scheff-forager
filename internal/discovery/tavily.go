package discovery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/scheff-of-staff/scheff-forager/internal/contract"
)

// DefaultTavilyURL is Tavily's search endpoint. Tavily is a search
// API built for LLM agents: one call returns ranked URLs plus a clean
// text snippet per result, which forager uses as the candidate Hint.
const DefaultTavilyURL = "https://api.tavily.com/search"

// Tavily is a discovery provider backed by the Tavily search API. It
// runs each request query and returns the result URLs as candidates.
// Like every provider it only FINDS — forager's fetchers still
// retrieve the page, so Tavily's snippet is a hint, never the
// document text.
type Tavily struct {
	APIKey string
	// BaseURL overrides the endpoint (tests).
	BaseURL string
	// MaxPerQuery bounds results per query. Default 5, max 20.
	MaxPerQuery int
	// Depth is "basic" (1 credit) or "advanced" (2 credits).
	Depth  string
	Client *http.Client
}

// NewTavily returns a Tavily provider. An empty key is a configuration
// error surfaced by the registry at startup.
func NewTavily(apiKey string, maxPerQuery int, depth string) *Tavily {
	if maxPerQuery <= 0 {
		maxPerQuery = 5
	}
	if maxPerQuery > 20 {
		maxPerQuery = 20
	}
	if depth != "advanced" {
		depth = "basic"
	}
	return &Tavily{
		APIKey:      apiKey,
		BaseURL:     DefaultTavilyURL,
		MaxPerQuery: maxPerQuery,
		Depth:       depth,
		Client:      &http.Client{Timeout: 30 * time.Second},
	}
}

// Name implements Provider.
func (*Tavily) Name() string { return "tavily" }

type tavilyRequest struct {
	Query       string `json:"query"`
	MaxResults  int    `json:"max_results"`
	SearchDepth string `json:"search_depth"`
	Topic       string `json:"topic"`
	TimeRange   string `json:"time_range,omitempty"`
}

type tavilyResponse struct {
	Results []struct {
		Title   string  `json:"title"`
		URL     string  `json:"url"`
		Content string  `json:"content"`
		Score   float64 `json:"score"`
	} `json:"results"`
	Detail any `json:"detail,omitempty"`
}

// timeRange maps the request's day window onto Tavily's buckets.
func timeRange(days int) string {
	switch {
	case days <= 0:
		return ""
	case days <= 1:
		return "day"
	case days <= 7:
		return "week"
	case days <= 31:
		return "month"
	default:
		return "year"
	}
}

// Discover implements Provider. Queries run sequentially (they are
// few, and Tavily rate-limits); a failing query is skipped and the
// joined error is returned alongside whatever the others found, so
// the pipeline records it without losing good results.
func (t *Tavily) Discover(ctx context.Context, req contract.GatherRequest) ([]Candidate, error) {
	if t.APIKey == "" {
		return nil, errors.New("tavily: API key not configured")
	}
	if len(req.Queries) == 0 {
		return nil, nil
	}
	base := t.BaseURL
	if base == "" {
		base = DefaultTavilyURL
	}
	client := t.Client
	if client == nil {
		client = http.DefaultClient
	}

	var out []Candidate
	var errs []error
	seen := map[string]bool{}
	for _, q := range req.Queries {
		body, _ := json.Marshal(tavilyRequest{
			Query:       q,
			MaxResults:  t.MaxPerQuery,
			SearchDepth: t.Depth,
			Topic:       "general",
			TimeRange:   timeRange(req.Scope.TimeWindowDays),
		})
		hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, base, bytes.NewReader(body))
		if err != nil {
			errs = append(errs, fmt.Errorf("tavily %q: %w", q, err))
			continue
		}
		hreq.Header.Set("Content-Type", "application/json")
		hreq.Header.Set("Authorization", "Bearer "+t.APIKey)
		resp, err := client.Do(hreq)
		if err != nil {
			errs = append(errs, fmt.Errorf("tavily %q: %w", q, err))
			continue
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			msg := strings.TrimSpace(string(raw))
			if len(msg) > 200 {
				msg = msg[:200]
			}
			errs = append(errs, fmt.Errorf("tavily %q: HTTP %d: %s", q, resp.StatusCode, msg))
			continue
		}
		var parsed tavilyResponse
		if err := json.Unmarshal(raw, &parsed); err != nil {
			errs = append(errs, fmt.Errorf("tavily %q: decode: %w", q, err))
			continue
		}
		for _, r := range parsed.Results {
			u := strings.TrimSpace(r.URL)
			if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
				continue
			}
			if seen[u] {
				continue
			}
			seen[u] = true
			hint := strings.TrimSpace(r.Title)
			if c := strings.TrimSpace(r.Content); c != "" {
				if len(c) > 500 {
					c = c[:500]
				}
				hint += " — " + c
			}
			out = append(out, Candidate{URL: u, Provider: "tavily", Hint: hint})
		}
	}
	return out, errors.Join(errs...)
}
