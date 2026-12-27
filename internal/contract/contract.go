// Package contract defines forager's public input/output shapes.
//
// This is the stable surface other people's research pipelines are
// meant to integrate against: a GatherRequest in, EvidenceDocs out.
// Everything else in the module (plugins, pipeline, server) is an
// implementation detail that may change; these types change only
// with a version bump and a note in docs/contract.md.
package contract

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"
)

// Defaults applied by (*GatherRequest).Validate when the caller leaves
// a Scope field at its zero value.
const (
	DefaultMaxDocs       = 40
	DefaultMaxFetchBytes = int64(2 * 1024 * 1024)  // 2 MiB per document
	MaxMaxFetchBytes     = int64(32 * 1024 * 1024) // 32 MiB: room for a 30 MB PDF
	MaxMaxDocs           = 500
	MaxSeeds             = 200
	MaxQueries           = 50
)

// Scope bounds a gather run. Zero values mean "use the default".
type Scope struct {
	// MaxDocs caps the number of EvidenceDocs returned (after dedupe).
	MaxDocs int `json:"max_docs"`
	// TimeWindowDays, when > 0, asks discovery providers that support
	// recency filtering to prefer documents published within the
	// window. Advisory: not every provider can honour it.
	TimeWindowDays int `json:"time_window_days"`
	// MaxFetchBytes caps bytes read per document; larger bodies are
	// truncated, not rejected. Clamped to MaxMaxFetchBytes.
	MaxFetchBytes int64 `json:"max_fetch_bytes"`
}

// GatherRequest is the input to POST /gather.
type GatherRequest struct {
	// ID is the caller's job identifier, echoed back on the result and
	// used as the dedupe key for callbacks. Required.
	ID string `json:"id"`
	// Directive is the 1–3 sentence statement of what is being
	// researched. Processors use it to score relevance. Required.
	Directive string `json:"directive"`
	// Queries are search strings for discovery providers that take
	// them (search APIs, feeds with filters). Optional.
	Queries []string `json:"queries,omitempty"`
	// Seeds are explicit URLs to fetch regardless of discovery. Optional,
	// but at least one of Queries or Seeds must be non-empty.
	Seeds []string `json:"seeds,omitempty"`
	// Scope bounds the run; see Scope.
	Scope Scope `json:"scope"`
	// Providers names the discovery plugins to run, in order. Empty
	// means "every enabled provider". Unknown names are an error at
	// pipeline build time, not silently ignored.
	Providers []string `json:"providers,omitempty"`
	// Callback, when set, is POSTed the GatherResult on completion
	// instead of (not in addition to) the synchronous response. Must be
	// an http(s) URL. Optional.
	Callback string `json:"callback,omitempty"`
	// RawMIME lists the (sniffed) MIME types whose original bytes are
	// returned in EvidenceDoc.Raw, for consumers that hand the file
	// itself to a model. Only RawMIMEAllowed values; empty means none.
	RawMIME []string `json:"raw_mime,omitempty"`
	// Tags are usage labels for the model calls made on this request's
	// behalf: `key:value` strings such as `kind:research` or
	// `project:<slug>`, forwarded to the model gateway on every call so
	// the caller's project is charged for them. Optional; at most
	// MaxTags. Forager adds its own `service:forager` and
	// `stage:gather-score`, replacing any `service:` or `stage:` tag the
	// caller sent (contract 0.6).
	Tags []string `json:"tags,omitempty"`
	// Session names the caller's run (`<kind>/<slug>/<run>`), forwarded
	// as the gateway's session id so the calls of one run group together.
	// Optional (contract 0.6).
	Session string `json:"session,omitempty"`
}

// RawMIMEAllowed is the set of types raw_mime may name. Kept small on
// purpose: raw bytes are large and only useful where text extraction
// loses the document's structure.
var RawMIMEAllowed = map[string]bool{"application/pdf": true}

// WantsRaw reports whether docs of this MIME type carry their bytes.
func (r *GatherRequest) WantsRaw(mime string) bool {
	for _, m := range r.RawMIME {
		if m == mime {
			return true
		}
	}
	return false
}

// Validate checks required fields, clamps bounds, and applies defaults
// in place. It is the single place input hygiene happens so every
// entry point (HTTP, CLI, tests) gets identical behaviour.
func (r *GatherRequest) Validate() error {
	r.ID = strings.TrimSpace(r.ID)
	r.Directive = strings.TrimSpace(r.Directive)
	if r.ID == "" {
		return errors.New("id is required")
	}
	if r.Directive == "" {
		return errors.New("directive is required")
	}
	if err := r.validateLabels(); err != nil {
		return err
	}
	r.Queries = cleanStrings(r.Queries, MaxQueries)
	r.Seeds = cleanStrings(r.Seeds, MaxSeeds)
	for _, s := range r.Seeds {
		if !strings.HasPrefix(s, "http://") && !strings.HasPrefix(s, "https://") {
			return errors.New("seed is not http(s): " + s)
		}
	}
	if len(r.Queries) == 0 && len(r.Seeds) == 0 {
		return errors.New("at least one of queries or seeds is required")
	}
	if r.Scope.MaxDocs <= 0 {
		r.Scope.MaxDocs = DefaultMaxDocs
	}
	if r.Scope.MaxDocs > MaxMaxDocs {
		r.Scope.MaxDocs = MaxMaxDocs
	}
	if r.Scope.MaxFetchBytes <= 0 {
		r.Scope.MaxFetchBytes = DefaultMaxFetchBytes
	}
	if r.Scope.MaxFetchBytes > MaxMaxFetchBytes {
		r.Scope.MaxFetchBytes = MaxMaxFetchBytes
	}
	r.RawMIME = cleanStrings(r.RawMIME, 8)
	for _, m := range r.RawMIME {
		if !RawMIMEAllowed[m] {
			return errors.New("raw_mime not supported: " + m)
		}
	}
	if r.Scope.TimeWindowDays < 0 {
		r.Scope.TimeWindowDays = 0
	}
	r.Providers = cleanStrings(r.Providers, 32)
	r.Callback = strings.TrimSpace(r.Callback)
	if r.Callback != "" && !strings.HasPrefix(r.Callback, "http://") && !strings.HasPrefix(r.Callback, "https://") {
		return errors.New("callback must be an http(s) URL")
	}
	return nil
}

// cleanStrings trims, drops empties, dedupes (first wins), and caps.
func cleanStrings(in []string, cap int) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
		if len(out) >= cap {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// Source records where an EvidenceDoc came from.
type Source struct {
	// Provider is the discovery plugin that surfaced the URL
	// ("seeds", "tavily", "rss", ...).
	Provider string `json:"provider"`
	// URL is the canonical URL after redirects.
	URL string `json:"url"`
	// Via is how the bytes were obtained: "direct" or "wayback".
	Via string `json:"via,omitempty"`
	// FetchedAt is when the bytes were retrieved.
	FetchedAt time.Time `json:"fetched_at"`
}

// EvidenceDoc is one normalized document. Weight and Validity are
// advisory scores in [0,1] for the consumer's own judgment, not
// verdicts.
type EvidenceDoc struct {
	// ID is DocID(Source.URL) — stable across runs for the same URL.
	ID     string `json:"id"`
	Source Source `json:"source"`
	Title  string `json:"title"`
	// MIME is the detected content type: text/html, application/pdf,
	// text/markdown, text/plain.
	MIME string `json:"mime"`
	// Text is the extracted body text, capped by the processor.
	Text string `json:"text"`
	// Summary is a short cheap-model abstract (3–5 sentences).
	Summary string `json:"summary,omitempty"`
	// People are named authors/subjects found in the document.
	People []string `json:"people,omitempty"`
	// PublishedAt is best-effort, as found in the document; may be "".
	PublishedAt string `json:"published_at,omitempty"`
	// Weight is relevance to the directive.
	Weight float64 `json:"weight"`
	// Validity is source credibility (heuristics blended with a
	// cheap-model judgment).
	Validity float64 `json:"validity"`
	// Raw is the original document bytes (base64 on the wire), set only
	// when the request's raw_mime names this doc's MIME and the body
	// was not truncated (a cut PDF is unreadable).
	Raw []byte `json:"raw,omitempty"`
	// Truncated is true when the body hit scope.max_fetch_bytes.
	Truncated bool `json:"truncated,omitempty"`
}

// GatherError records a per-document failure without failing the run.
type GatherError struct {
	URL     string `json:"url"`
	Stage   string `json:"stage"` // discover | fetch | process
	Message string `json:"message"`
}

// Stats summarizes a run for the caller's logs/dashboard.
type Stats struct {
	Discovered int   `json:"discovered"`
	Fetched    int   `json:"fetched"`
	Processed  int   `json:"processed"`
	Skipped    int   `json:"skipped"`
	ElapsedMS  int64 `json:"elapsed_ms"`
}

// GatherResult is the output of a gather run.
type GatherResult struct {
	ID     string        `json:"id"`
	Docs   []EvidenceDoc `json:"docs"`
	Errors []GatherError `json:"errors,omitempty"`
	Stats  Stats         `json:"stats"`
}

// DocID returns the stable identifier for a canonical URL: the hex
// SHA-256 of the URL string. Callers dedupe on it across runs.
func DocID(canonicalURL string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(canonicalURL)))
	return hex.EncodeToString(sum[:])
}
