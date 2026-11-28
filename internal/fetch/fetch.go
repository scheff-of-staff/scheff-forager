// Package fetch defines the Fetcher plugin interface: retrieve the
// bytes behind a candidate URL.
//
// Fetchers are deliberately dumb about content: they return bytes
// plus the observed MIME type and the final URL after redirects, and
// nothing else. Content understanding lives in processors. The one
// piece of judgment a fetcher may exercise is *how* to get the bytes
// (retry via an archive, present as a browser) — never *what* they
// mean.
package fetch

import "context"

// Result is a fetched document body plus transport metadata.
type Result struct {
	// URL is the candidate URL as requested.
	URL string
	// FinalURL is where the bytes actually came from after redirects
	// and any archive fallback. Becomes EvidenceDoc.Source.URL.
	FinalURL string
	// Via is "direct" or "wayback" (or a future fallback's name).
	Via string
	// Status is the final HTTP status code.
	Status int
	// MIME is the declared Content-Type media type (lower-cased, no
	// parameters), or "" if the server sent none. Processors may
	// sniff the body and override it.
	MIME string
	// Body is the response body, truncated to the caller's byte cap.
	Body []byte
	// Truncated is true when Body hit the cap.
	Truncated bool
}

// Fetcher is the fetch plugin interface.
type Fetcher interface {
	// Name is the stable config identifier ("http", "pdf", "file").
	Name() string
	// Fetch retrieves url, reading at most maxBytes of body. It returns
	// an error for transport failures and non-2xx final responses; the
	// pipeline records the error against the URL and moves on.
	Fetch(ctx context.Context, url string, maxBytes int64) (*Result, error)
}
