package pipeline

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/scheff-of-staff/scheff-forager/internal/contract"
	"github.com/scheff-of-staff/scheff-forager/internal/discovery"
	"github.com/scheff-of-staff/scheff-forager/internal/fetch"
	"github.com/scheff-of-staff/scheff-forager/internal/llm"
	"github.com/scheff-of-staff/scheff-forager/internal/process"
	"github.com/scheff-of-staff/scheff-forager/internal/registry"
)

// The pipeline hands every processor a context carrying the run's usage
// labels: the caller's tags plus forager's own service and stage, and
// the caller's session. The score processor's model calls then reach the
// gateway attributed to the caller's project.

// labelProc records the labels each processed document was given.
type labelProc struct {
	mu   sync.Mutex
	seen []llm.Labels
}

func (*labelProc) Name() string { return "score" }
func (p *labelProc) Process(ctx context.Context, _ process.Input, doc *contract.EvidenceDoc) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seen = append(p.seen, llm.LabelsFrom(ctx))
	doc.Weight = 0.5
	return nil
}

func labelledSet(p *labelProc) *registry.Set {
	return &registry.Set{
		Providers:  []discovery.Provider{&fakeProvider{name: "seeds", cands: cands("seeds", "https://a/1", "https://a/2")}},
		Fetchers:   []fetch.Fetcher{&fakeFetcher{name: "http", bodies: map[string]string{"https://a/1": "One", "https://a/2": "Two"}}},
		Processors: []process.Processor{p},
	}
}

func TestRun_LabelsEveryModelCallForTheCaller(t *testing.T) {
	p := &labelProc{}
	r := req("https://a/1", "https://a/2")
	r.Tags = []string{"kind:research", "project:solar-panels", "owner:operator"}
	r.Session = "research/solar-panels/20261226T100000Z"
	if _, err := New(labelledSet(p), Options{}).Run(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	if len(p.seen) != 2 {
		t.Fatalf("processed = %d, want 2", len(p.seen))
	}
	for _, l := range p.seen {
		if got := strings.Join(l.Tags, ","); got != "kind:research,project:solar-panels,owner:operator,service:forager,stage:gather-score" {
			t.Errorf("tags = %q", got)
		}
		if l.Session != "research/solar-panels/20261226T100000Z" {
			t.Errorf("session = %q", l.Session)
		}
	}
}

func TestRun_ForagerNamesItselfAsTheServiceAndStage(t *testing.T) {
	// A caller's own service and stage tags describe the caller's call,
	// not forager's: they are replaced, never doubled.
	p := &labelProc{}
	r := req("https://a/1")
	r.Tags = []string{"service:runner", "stage:plan", "kind:research", "project:x"}
	if _, err := New(labelledSet(p), Options{}).Run(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(p.seen[0].Tags, ","); got != "kind:research,project:x,service:forager,stage:gather-score" {
		t.Errorf("tags = %q", got)
	}
}

func TestRun_LabelsItsCallsEvenWhenTheCallerSentNone(t *testing.T) {
	p := &labelProc{}
	if _, err := New(labelledSet(p), Options{}).Run(context.Background(), req("https://a/1")); err != nil {
		t.Fatal(err)
	}
	l := p.seen[0]
	if got := strings.Join(l.Tags, ","); got != "service:forager,stage:gather-score" {
		t.Errorf("tags = %q", got)
	}
	if l.Session != "" {
		t.Errorf("session invented: %q", l.Session)
	}
}
