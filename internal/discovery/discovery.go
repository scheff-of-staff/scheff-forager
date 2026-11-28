// Package discovery defines the Provider plugin interface: given a
// GatherRequest, produce candidate documents to fetch.
//
// A provider knows how to FIND things (a search API, a feed, a
// sitemap, an explicit seed list, a corporate document store). It
// never fetches page bodies or judges relevance — that is the job of
// fetchers and processors. Keeping discovery mechanical is what lets
// other people swap in their own source mix without touching the
// pipeline.
package discovery

import (
	"context"

	"github.com/scheff-of-staff/scheff-forager/internal/contract"
)

// Candidate is one thing a provider thinks is worth fetching.
type Candidate struct {
	// URL to fetch. Must be http(s). Providers should not pre-fetch.
	URL string
	// Provider is the plugin name that surfaced it; copied onto
	// EvidenceDoc.Source.Provider.
	Provider string
	// Hint is optional provider-supplied context (a search snippet,
	// a feed title) that processors may use to help scoring. It is
	// UNTRUSTED text like everything else from the network.
	Hint string
}

// Provider is the discovery plugin interface.
type Provider interface {
	// Name is the stable identifier used in GatherRequest.Providers
	// and in config. Lower-case, no spaces.
	Name() string
	// Discover returns candidates for the request. Returning
	// (nil, nil) is fine — it just means this provider had nothing.
	// Errors are recorded per-provider by the pipeline and do not
	// fail the run.
	Discover(ctx context.Context, req contract.GatherRequest) ([]Candidate, error)
}
