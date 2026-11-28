package pipeline

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/scheff-of-staff/scheff-forager/internal/contract"
	"github.com/scheff-of-staff/scheff-forager/internal/discovery"
	"github.com/scheff-of-staff/scheff-forager/internal/fetch"
	"github.com/scheff-of-staff/scheff-forager/internal/process"
	"github.com/scheff-of-staff/scheff-forager/internal/registry"
)

// ── fakes ─────────────────────────────────────────────────────────

type fakeProvider struct {
	name  string
	cands []discovery.Candidate
	err   error
}

func (f *fakeProvider) Name() string { return f.name }
func (f *fakeProvider) Discover(context.Context, contract.GatherRequest) ([]discovery.Candidate, error) {
	return f.cands, f.err
}

type fakeFetcher struct {
	name   string
	bodies map[string]string
	fail   map[string]error
}

func (f *fakeFetcher) Name() string { return f.name }
func (f *fakeFetcher) Fetch(_ context.Context, url string, _ int64) (*fetch.Result, error) {
	if err, ok := f.fail[url]; ok {
		return nil, err
	}
	body, ok := f.bodies[url]
	if !ok {
		return nil, &fetch.StatusError{Code: 404, URL: url}
	}
	return &fetch.Result{URL: url, FinalURL: url, Via: "direct", Status: 200, MIME: "text/plain", Body: []byte(body)}, nil
}

type fakeProc struct {
	name string
	fn   func(in process.Input, doc *contract.EvidenceDoc) error
}

func (f *fakeProc) Name() string { return f.name }
func (f *fakeProc) Process(_ context.Context, in process.Input, doc *contract.EvidenceDoc) error {
	return f.fn(in, doc)
}

// titleFromBody is a stand-in extract: Title = first word, Text = body.
var titleFromBody = &fakeProc{name: "extract", fn: func(in process.Input, doc *contract.EvidenceDoc) error {
	body := string(in.Raw.Body)
	doc.Text = body
	doc.Title = strings.Fields(body)[0]
	return nil
}}

// weightFromLen is a stand-in score: Weight = len(Text)/100 capped at 1.
var weightFromLen = &fakeProc{name: "score", fn: func(_ process.Input, doc *contract.EvidenceDoc) error {
	w := float64(len(doc.Text)) / 100
	if w > 1 {
		w = 1
	}
	doc.Weight = w
	return nil
}}

func cands(provider string, urls ...string) []discovery.Candidate {
	out := make([]discovery.Candidate, 0, len(urls))
	for _, u := range urls {
		out = append(out, discovery.Candidate{URL: u, Provider: provider})
	}
	return out
}

func req(urls ...string) contract.GatherRequest {
	return contract.GatherRequest{ID: "job", Directive: "what", Seeds: urls}
}

// ── tests ─────────────────────────────────────────────────────────

func TestRun_EndToEnd(t *testing.T) {
	set := &registry.Set{
		Providers:  []discovery.Provider{&fakeProvider{name: "seeds", cands: cands("seeds", "https://a/short", "https://b/long")}},
		Fetchers:   []fetch.Fetcher{&fakeFetcher{name: "http", bodies: map[string]string{"https://a/short": "Alpha tiny", "https://b/long": "Beta " + strings.Repeat("x", 200)}}},
		Processors: []process.Processor{titleFromBody, weightFromLen},
	}
	res, err := New(set, Options{}).Run(context.Background(), req("https://a/short", "https://b/long"))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Docs) != 2 {
		t.Fatalf("docs = %d, want 2: %+v", len(res.Docs), res.Errors)
	}
	// Sorted by weight desc: the long one first.
	if res.Docs[0].Title != "Beta" || res.Docs[1].Title != "Alpha" {
		t.Fatalf("order = %q, %q", res.Docs[0].Title, res.Docs[1].Title)
	}
	d := res.Docs[1]
	if d.ID != contract.DocID("https://a/short") {
		t.Fatalf("ID = %q", d.ID)
	}
	if d.Source.Provider != "seeds" || d.Source.URL != "https://a/short" || d.Source.Via != "direct" || d.Source.FetchedAt.IsZero() {
		t.Fatalf("Source = %+v", d.Source)
	}
	if d.MIME != "text/plain" || d.Text != "Alpha tiny" {
		t.Fatalf("doc = %+v", d)
	}
	if res.Stats.Discovered != 2 || res.Stats.Fetched != 2 || res.Stats.Processed != 2 || res.Stats.Skipped != 0 {
		t.Fatalf("stats = %+v", res.Stats)
	}
	if len(res.Errors) != 0 {
		t.Fatalf("errors = %+v", res.Errors)
	}
	if res.ID != "job" {
		t.Fatalf("ID echo = %q", res.ID)
	}
}

func TestRun_DedupesAcrossProviders(t *testing.T) {
	set := &registry.Set{
		Providers: []discovery.Provider{
			&fakeProvider{name: "seeds", cands: cands("seeds", "https://a/1", "https://a/2")},
			&fakeProvider{name: "other", cands: cands("other", "https://a/2", "https://a/3")},
		},
		Fetchers:   []fetch.Fetcher{&fakeFetcher{name: "http", bodies: map[string]string{"https://a/1": "One", "https://a/2": "Two", "https://a/3": "Three"}}},
		Processors: []process.Processor{titleFromBody},
	}
	res, err := New(set, Options{}).Run(context.Background(), req("https://a/1"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Stats.Discovered != 3 || len(res.Docs) != 3 {
		t.Fatalf("discovered=%d docs=%d", res.Stats.Discovered, len(res.Docs))
	}
	// First provider wins attribution for the duplicate.
	for _, d := range res.Docs {
		if d.Source.URL == "https://a/2" && d.Source.Provider != "seeds" {
			t.Fatalf("dup attribution = %q, want seeds", d.Source.Provider)
		}
	}
}

func TestRun_CapsAtMaxDocs(t *testing.T) {
	urls := []string{"https://a/1", "https://a/2", "https://a/3", "https://a/4", "https://a/5"}
	bodies := map[string]string{}
	for _, u := range urls {
		bodies[u] = "Doc " + u
	}
	set := &registry.Set{
		Providers:  []discovery.Provider{&fakeProvider{name: "seeds", cands: cands("seeds", urls...)}},
		Fetchers:   []fetch.Fetcher{&fakeFetcher{name: "http", bodies: bodies}},
		Processors: []process.Processor{titleFromBody},
	}
	r := req(urls...)
	r.Scope.MaxDocs = 2
	res, err := New(set, Options{}).Run(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Docs) != 2 || res.Stats.Skipped != 3 || res.Stats.Discovered != 5 {
		t.Fatalf("docs=%d skipped=%d discovered=%d", len(res.Docs), res.Stats.Skipped, res.Stats.Discovered)
	}
}

func TestRun_FetchErrorRecordedRunContinues(t *testing.T) {
	set := &registry.Set{
		Providers: []discovery.Provider{&fakeProvider{name: "seeds", cands: cands("seeds", "https://a/ok", "https://a/blocked")}},
		Fetchers: []fetch.Fetcher{&fakeFetcher{name: "http",
			bodies: map[string]string{"https://a/ok": "Fine"},
			fail:   map[string]error{"https://a/blocked": &fetch.StatusError{Code: 403, URL: "https://a/blocked"}}}},
		Processors: []process.Processor{titleFromBody},
	}
	res, err := New(set, Options{}).Run(context.Background(), req("https://a/ok", "https://a/blocked"))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Docs) != 1 || res.Docs[0].Title != "Fine" {
		t.Fatalf("docs = %+v", res.Docs)
	}
	if len(res.Errors) != 1 || res.Errors[0].Stage != "fetch" || res.Errors[0].URL != "https://a/blocked" || !strings.Contains(res.Errors[0].Message, "HTTP 403") {
		t.Fatalf("errors = %+v", res.Errors)
	}
	if res.Stats.Fetched != 1 {
		t.Fatalf("fetched = %d", res.Stats.Fetched)
	}
}

func TestRun_FetcherFallbackOrder(t *testing.T) {
	first := &fakeFetcher{name: "first", fail: map[string]error{"https://a/x": errors.New("nope")}}
	second := &fakeFetcher{name: "second", bodies: map[string]string{"https://a/x": "Rescued"}}
	set := &registry.Set{
		Providers:  []discovery.Provider{&fakeProvider{name: "seeds", cands: cands("seeds", "https://a/x")}},
		Fetchers:   []fetch.Fetcher{first, second},
		Processors: []process.Processor{titleFromBody},
	}
	res, err := New(set, Options{}).Run(context.Background(), req("https://a/x"))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Docs) != 1 || res.Docs[0].Title != "Rescued" || len(res.Errors) != 0 {
		t.Fatalf("docs=%+v errors=%+v", res.Docs, res.Errors)
	}
}

func TestRun_ProviderErrorRecorded(t *testing.T) {
	set := &registry.Set{
		Providers: []discovery.Provider{
			&fakeProvider{name: "flaky", err: errors.New("api down")},
			&fakeProvider{name: "seeds", cands: cands("seeds", "https://a/1")},
		},
		Fetchers:   []fetch.Fetcher{&fakeFetcher{name: "http", bodies: map[string]string{"https://a/1": "One"}}},
		Processors: []process.Processor{titleFromBody},
	}
	res, err := New(set, Options{}).Run(context.Background(), req("https://a/1"))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Docs) != 1 {
		t.Fatalf("docs = %d", len(res.Docs))
	}
	if len(res.Errors) != 1 || res.Errors[0].Stage != "discover" || res.Errors[0].URL != "flaky" {
		t.Fatalf("errors = %+v", res.Errors)
	}
}

func TestRun_UnknownProviderInRequestFails(t *testing.T) {
	set := &registry.Set{
		Providers:  []discovery.Provider{&fakeProvider{name: "seeds"}},
		Fetchers:   []fetch.Fetcher{&fakeFetcher{name: "http"}},
		Processors: []process.Processor{titleFromBody},
	}
	r := req("https://a/1")
	r.Providers = []string{"tavily"}
	if _, err := New(set, Options{}).Run(context.Background(), r); err == nil || !strings.Contains(err.Error(), "tavily") {
		t.Fatalf("expected unknown-provider error, got %v", err)
	}
}

func TestRun_ProcessorErrorKeepsDocAndRecords(t *testing.T) {
	boom := &fakeProc{name: "score", fn: func(process.Input, *contract.EvidenceDoc) error { return errors.New("model down") }}
	set := &registry.Set{
		Providers:  []discovery.Provider{&fakeProvider{name: "seeds", cands: cands("seeds", "https://a/1")}},
		Fetchers:   []fetch.Fetcher{&fakeFetcher{name: "http", bodies: map[string]string{"https://a/1": "Kept text"}}},
		Processors: []process.Processor{titleFromBody, boom},
	}
	res, err := New(set, Options{}).Run(context.Background(), req("https://a/1"))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Docs) != 1 || res.Docs[0].Title != "Kept" {
		t.Fatalf("doc should be kept with extract's work: %+v", res.Docs)
	}
	if len(res.Errors) != 1 || res.Errors[0].Stage != "process" || !strings.HasPrefix(res.Errors[0].Message, "score: ") {
		t.Fatalf("errors = %+v", res.Errors)
	}
	if res.Stats.Processed != 0 || res.Stats.Fetched != 1 {
		t.Fatalf("stats = %+v", res.Stats)
	}
}

func TestRun_EmptyDocSkipped(t *testing.T) {
	blank := &fakeProc{name: "extract", fn: func(process.Input, *contract.EvidenceDoc) error { return nil }}
	set := &registry.Set{
		Providers:  []discovery.Provider{&fakeProvider{name: "seeds", cands: cands("seeds", "https://a/1")}},
		Fetchers:   []fetch.Fetcher{&fakeFetcher{name: "http", bodies: map[string]string{"https://a/1": ""}}},
		Processors: []process.Processor{blank},
	}
	res, err := New(set, Options{}).Run(context.Background(), req("https://a/1"))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Docs) != 0 || res.Stats.Skipped != 1 {
		t.Fatalf("docs=%d skipped=%d", len(res.Docs), res.Stats.Skipped)
	}
}

func TestRun_InvalidRequest(t *testing.T) {
	set := &registry.Set{Fetchers: []fetch.Fetcher{&fakeFetcher{name: "http"}}}
	if _, err := New(set, Options{}).Run(context.Background(), contract.GatherRequest{ID: "j"}); err == nil {
		t.Fatal("expected validation error")
	}
}

func TestNew_NilSetPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic on nil set")
		}
	}()
	New(nil, Options{})
}

// rawFetcher returns fixed bodies with a chosen MIME and truncation.
type rawFetcher struct {
	body      []byte
	mime      string
	truncated bool
}

func (f *rawFetcher) Name() string { return "http" }
func (f *rawFetcher) Fetch(_ context.Context, url string, _ int64) (*fetch.Result, error) {
	return &fetch.Result{URL: url, FinalURL: url, Via: "direct", Status: 200, MIME: f.mime, Body: f.body, Truncated: f.truncated}, nil
}

// pdfAware mimics extract: PDFs get a MIME and URL title, no text.
var pdfAware = &fakeProc{name: "extract", fn: func(in process.Input, doc *contract.EvidenceDoc) error {
	if strings.HasPrefix(string(in.Raw.Body), "%PDF-") {
		doc.MIME = "application/pdf"
		doc.Title = "doc.pdf"
		return nil
	}
	doc.Text = string(in.Raw.Body)
	doc.Title = "page"
	return nil
}}

func rawRun(t *testing.T, f *rawFetcher, rawMIME []string) contract.EvidenceDoc {
	t.Helper()
	set := &registry.Set{
		Providers:  []discovery.Provider{&fakeProvider{name: "seeds", cands: cands("seeds", "https://a/doc")}},
		Fetchers:   []fetch.Fetcher{f},
		Processors: []process.Processor{pdfAware},
	}
	r := req("https://a/doc")
	r.RawMIME = rawMIME
	res, err := New(set, Options{}).Run(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Docs) != 1 {
		t.Fatalf("docs = %d (%+v)", len(res.Docs), res.Errors)
	}
	return res.Docs[0]
}

func TestRun_RawPDFWhenRequested(t *testing.T) {
	pdf := []byte("%PDF-1.7\nbinary\x00\xff")
	d := rawRun(t, &rawFetcher{body: pdf, mime: "application/pdf"}, []string{"application/pdf"})
	if string(d.Raw) != string(pdf) || d.Truncated {
		t.Fatalf("raw = %q truncated = %v", d.Raw, d.Truncated)
	}
}

func TestRun_RawSniffedNotDeclared(t *testing.T) {
	// Servers often send PDFs as octet-stream; the sniffed MIME decides.
	d := rawRun(t, &rawFetcher{body: []byte("%PDF-1.4 x"), mime: "application/octet-stream"}, []string{"application/pdf"})
	if len(d.Raw) == 0 {
		t.Fatal("sniffed PDF did not return raw bytes")
	}
}

func TestRun_NoRawUnlessRequested(t *testing.T) {
	d := rawRun(t, &rawFetcher{body: []byte("%PDF-1.7 x"), mime: "application/pdf"}, nil)
	if d.Raw != nil {
		t.Fatal("raw returned without raw_mime")
	}
}

func TestRun_NoRawForOtherTypes(t *testing.T) {
	d := rawRun(t, &rawFetcher{body: []byte("hello page"), mime: "text/html"}, []string{"application/pdf"})
	if d.Raw != nil || d.Text != "hello page" {
		t.Fatalf("html doc = %+v", d)
	}
}

func TestRun_TruncatedPDFHasNoRaw(t *testing.T) {
	d := rawRun(t, &rawFetcher{body: []byte("%PDF-1.7 cut"), mime: "application/pdf", truncated: true}, []string{"application/pdf"})
	if d.Raw != nil {
		t.Fatal("a truncated PDF must not be returned as raw bytes")
	}
	if !d.Truncated {
		t.Fatal("truncated flag not set")
	}
}
