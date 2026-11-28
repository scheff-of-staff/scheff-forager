package discovery

import (
	"context"
	"net/url"
	"strings"

	"github.com/scheff-of-staff/scheff-forager/internal/contract"
)

// Seeds surfaces the request's explicit Seeds as candidates. It is
// the one provider with no external dependency, so it is always
// enabled and is what G0 ships with before any search plugin lands.
type Seeds struct{}

// NewSeeds returns the seeds provider.
func NewSeeds() *Seeds { return &Seeds{} }

// Name implements Provider.
func (*Seeds) Name() string { return "seeds" }

// Discover implements Provider. Seeds were already trimmed, deduped,
// and http(s)-checked by GatherRequest.Validate; this re-parses each
// one so a malformed URL that slipped through (e.g. "https://") is
// dropped rather than handed to a fetcher.
func (*Seeds) Discover(_ context.Context, req contract.GatherRequest) ([]Candidate, error) {
	out := make([]Candidate, 0, len(req.Seeds))
	seen := make(map[string]bool, len(req.Seeds))
	for _, s := range req.Seeds {
		u, err := url.Parse(strings.TrimSpace(s))
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			continue
		}
		canon := u.String()
		if seen[canon] {
			continue
		}
		seen[canon] = true
		out = append(out, Candidate{URL: canon, Provider: "seeds"})
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}
