// Package pipeline runs discover → fetch → process over a plugin Set
// and assembles a GatherResult.
//
// Failure policy: a run only fails outright for bad input or an
// unknown provider name. Every per-provider and per-document failure
// is recorded in GatherResult.Errors and the run continues — a
// research pass that loses three of forty sources is still useful,
// and the caller can see exactly which three and why.
package pipeline

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/scheff-of-staff/scheff-forager/internal/contract"
	"github.com/scheff-of-staff/scheff-forager/internal/discovery"
	"github.com/scheff-of-staff/scheff-forager/internal/fetch"
	"github.com/scheff-of-staff/scheff-forager/internal/llm"
	"github.com/scheff-of-staff/scheff-forager/internal/process"
	"github.com/scheff-of-staff/scheff-forager/internal/registry"
)

// Options tunes a Pipeline.
type Options struct {
	// Workers is the fetch+process concurrency. Default 4. Keep it
	// modest: polite to origins, and cheap-model calls are the real
	// bottleneck anyway.
	Workers int
	// Logger receives metadata-only events (ids, counts, durations,
	// stages). Document content is never logged.
	Logger *slog.Logger
}

// Pipeline is a reusable runner over one plugin Set.
type Pipeline struct {
	set  *registry.Set
	opts Options
}

// New builds a Pipeline. A nil set panics early rather than on first
// request — that is a wiring bug, not a runtime condition.
func New(set *registry.Set, opts Options) *Pipeline {
	if set == nil {
		panic("pipeline.New: nil plugin set")
	}
	if opts.Workers <= 0 {
		opts.Workers = 4
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &Pipeline{set: set, opts: opts}
}

// Run executes one gather request.
func (p *Pipeline) Run(ctx context.Context, req contract.GatherRequest) (*contract.GatherResult, error) {
	start := time.Now()
	if err := req.Validate(); err != nil {
		return nil, fmt.Errorf("invalid request: %w", err)
	}
	providers, err := p.set.Subset(req.Providers)
	if err != nil {
		return nil, err
	}
	if len(p.set.Fetchers) == 0 {
		return nil, errors.New("no fetchers enabled")
	}

	// Every model call this run makes carries the caller's usage labels
	// and forager's own name and stage (Scheff contracts, "Usage labels").
	ctx = llm.WithLabels(ctx, runLabels(req))

	res := &contract.GatherResult{ID: req.ID, Docs: []contract.EvidenceDoc{}}
	var mu sync.Mutex
	record := func(e contract.GatherError) {
		mu.Lock()
		res.Errors = append(res.Errors, e)
		mu.Unlock()
	}

	// ── Discover ──────────────────────────────────────────────────
	var raw []discovery.Candidate
	for _, prov := range providers {
		cands, derr := prov.Discover(ctx, req)
		if derr != nil {
			record(contract.GatherError{URL: prov.Name(), Stage: "discover", Message: derr.Error()})
			continue
		}
		raw = append(raw, cands...)
	}
	seen := make(map[string]bool, len(raw))
	unique := make([]discovery.Candidate, 0, len(raw))
	for _, c := range raw {
		if c.URL == "" || seen[c.URL] {
			continue
		}
		seen[c.URL] = true
		unique = append(unique, c)
	}
	res.Stats.Discovered = len(unique)
	if len(unique) > req.Scope.MaxDocs {
		res.Stats.Skipped += len(unique) - req.Scope.MaxDocs
		unique = unique[:req.Scope.MaxDocs]
	}
	p.opts.Logger.Info("forager.discover", "job", req.ID, "providers", len(providers), "candidates", len(raw), "unique", res.Stats.Discovered, "capped_to", len(unique))

	// ── Fetch + process (bounded concurrency) ─────────────────────
	sem := make(chan struct{}, p.opts.Workers)
	var wg sync.WaitGroup
	for _, cand := range unique {
		if ctx.Err() != nil {
			record(contract.GatherError{URL: cand.URL, Stage: "fetch", Message: ctx.Err().Error()})
			continue
		}
		wg.Add(1)
		go func(c discovery.Candidate) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			fr, ferr := p.fetchOne(ctx, c.URL, req.Scope.MaxFetchBytes)
			if ferr != nil {
				record(contract.GatherError{URL: c.URL, Stage: "fetch", Message: ferr.Error()})
				return
			}
			mu.Lock()
			res.Stats.Fetched++
			mu.Unlock()

			doc := contract.EvidenceDoc{
				ID: contract.DocID(fr.FinalURL),
				Source: contract.Source{
					Provider:  c.Provider,
					URL:       fr.FinalURL,
					Via:       fr.Via,
					FetchedAt: time.Now().UTC(),
				},
				MIME: fr.MIME,
			}
			in := process.Input{Directive: req.Directive, Hint: c.Hint, Raw: fr}
			failed := false
			for _, proc := range p.set.Processors {
				if perr := proc.Process(ctx, in, &doc); perr != nil {
					record(contract.GatherError{URL: c.URL, Stage: "process", Message: proc.Name() + ": " + perr.Error()})
					failed = true
					break
				}
			}
			// The pipeline, not a processor, decides whether the bytes
			// travel back: only for requested types, never when cut.
			doc.Truncated = fr.Truncated
			if req.WantsRaw(doc.MIME) && !fr.Truncated {
				doc.Raw = fr.Body
			}
			in.Raw = nil // release the body; processors must not retain it

			mu.Lock()
			defer mu.Unlock()
			if doc.Title == "" && doc.Text == "" {
				res.Stats.Skipped++
				return
			}
			if !failed {
				res.Stats.Processed++
			}
			res.Docs = append(res.Docs, doc)
		}(cand)
	}
	wg.Wait()

	sort.SliceStable(res.Docs, func(i, j int) bool {
		if res.Docs[i].Weight != res.Docs[j].Weight {
			return res.Docs[i].Weight > res.Docs[j].Weight
		}
		return res.Docs[i].Source.URL < res.Docs[j].Source.URL
	})
	res.Stats.ElapsedMS = time.Since(start).Milliseconds()
	p.opts.Logger.Info("forager.done", "job", req.ID, "docs", len(res.Docs), "errors", len(res.Errors), "fetched", res.Stats.Fetched, "processed", res.Stats.Processed, "skipped", res.Stats.Skipped, "elapsed_ms", res.Stats.ElapsedMS)
	return res, nil
}

// fetchOne tries each enabled fetcher in order and returns the first
// success. When all fail, the error joins every attempt so the caller
// sees why each path was rejected.
func (p *Pipeline) fetchOne(ctx context.Context, url string, maxBytes int64) (*fetch.Result, error) {
	var errs []error
	for _, f := range p.set.Fetchers {
		r, err := f.Fetch(ctx, url, maxBytes)
		if err == nil {
			return r, nil
		}
		errs = append(errs, fmt.Errorf("%s: %w", f.Name(), err))
		if ctx.Err() != nil {
			break
		}
	}
	return nil, errors.Join(errs...)
}
