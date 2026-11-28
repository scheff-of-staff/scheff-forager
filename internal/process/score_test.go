package process

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/scheff-of-staff/scheff-forager/internal/contract"
)

// fakeLLM returns a canned reply (or error) and records the prompt.
type fakeLLM struct {
	reply  string
	err    error
	calls  int
	system string
	user   string
}

func (f *fakeLLM) CompleteJSON(_ context.Context, system, user string, _ int) (string, error) {
	f.calls++
	f.system = system
	f.user = user
	return f.reply, f.err
}

func baseDoc() *contract.EvidenceDoc {
	return &contract.EvidenceDoc{
		Title:  "A study",
		Text:   strings.Repeat("substantive text ", 120),
		Source: contract.Source{URL: "https://lab.example.edu/paper", Via: "direct"},
	}
}

func TestScore_HappyPath(t *testing.T) {
	f := &fakeLLM{reply: `{"summary":"  It finds X. ","weight":0.8,"validity":0.6,"people":["Jane Doe","  ","Jane Doe","Bob"]}`}
	doc := baseDoc()
	doc.PublishedAt = "2026-01-01"
	err := NewScore(f).Process(context.Background(), Input{Directive: "Does X happen?"}, doc)
	if err != nil {
		t.Fatal(err)
	}
	if f.calls != 1 {
		t.Fatalf("calls = %d", f.calls)
	}
	if doc.Summary != "It finds X." {
		t.Fatalf("Summary = %q", doc.Summary)
	}
	if doc.Weight != 0.8 {
		t.Fatalf("Weight = %v", doc.Weight)
	}
	// heuristic: 0.35 + https .10 + .edu .15 + date .10 + length .10 = 0.80 (no people before model)
	// blend: 0.5*0.80 + 0.5*0.6 = 0.70
	if doc.Validity != 0.7 {
		t.Fatalf("Validity = %v, want 0.7", doc.Validity)
	}
	if len(doc.People) != 2 || doc.People[0] != "Jane Doe" || doc.People[1] != "Bob" {
		t.Fatalf("People = %v", doc.People)
	}
	// Prompt hygiene: directive and untrusted framing both present.
	if !strings.Contains(f.user, "DIRECTIVE:\nDoes X happen?") || !strings.Contains(f.user, "DOCUMENT (untrusted)") {
		t.Fatalf("user prompt missing framing:\n%s", f.user)
	}
	if !strings.Contains(f.system, "UNTRUSTED") {
		t.Fatal("system prompt must mark document as untrusted")
	}
}

func TestScore_ClampsOutOfRange(t *testing.T) {
	f := &fakeLLM{reply: `{"summary":"s","weight":7,"validity":-2,"people":[]}`}
	doc := baseDoc()
	if err := NewScore(f).Process(context.Background(), Input{Directive: "d"}, doc); err != nil {
		t.Fatal(err)
	}
	if doc.Weight != 1 {
		t.Fatalf("Weight = %v, want 1", doc.Weight)
	}
	// heuristic 0.35+.10+.15+.10(len) = 0.70; model validity clamps to 0 → 0.35
	if doc.Validity != 0.35 {
		t.Fatalf("Validity = %v, want 0.35", doc.Validity)
	}
}

func TestScore_MalformedJSONKeepsHeuristic(t *testing.T) {
	f := &fakeLLM{reply: `not json`}
	doc := baseDoc()
	err := NewScore(f).Process(context.Background(), Input{Directive: "d"}, doc)
	if err == nil || !strings.Contains(err.Error(), "non-JSON") {
		t.Fatalf("err = %v", err)
	}
	if doc.Weight != 0.5 || doc.Validity != 0.7 || doc.Summary != "" {
		t.Fatalf("fallback fields wrong: %+v", doc)
	}
}

func TestScore_LLMErrorKeepsHeuristic(t *testing.T) {
	f := &fakeLLM{err: errors.New("boom")}
	doc := baseDoc()
	err := NewScore(f).Process(context.Background(), Input{Directive: "d"}, doc)
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v", err)
	}
	if doc.Weight != 0.5 || doc.Validity != 0.7 {
		t.Fatalf("fallback fields wrong: %+v", doc)
	}
}

func TestScore_EmptyTextSkipsModel(t *testing.T) {
	f := &fakeLLM{reply: `{"weight":1}`}
	doc := baseDoc()
	doc.Text = "   "
	if err := NewScore(f).Process(context.Background(), Input{Directive: "d"}, doc); err != nil {
		t.Fatal(err)
	}
	if f.calls != 0 {
		t.Fatalf("model must not be called for empty text, calls = %d", f.calls)
	}
	if doc.Weight != 0.3 {
		t.Fatalf("Weight = %v, want 0.3", doc.Weight)
	}
	// heuristic without length bonus: 0.35+.10+.15 = 0.60
	if doc.Validity != 0.6 {
		t.Fatalf("Validity = %v, want 0.6", doc.Validity)
	}
}

func TestScore_NilClientErrors(t *testing.T) {
	doc := baseDoc()
	err := NewScore(nil).Process(context.Background(), Input{Directive: "d"}, doc)
	if err == nil {
		t.Fatal("expected error with nil client")
	}
	if doc.Validity != 0.7 {
		t.Fatalf("heuristic should still apply, got %v", doc.Validity)
	}
}

func TestHeuristicValidity(t *testing.T) {
	cases := []struct {
		name string
		doc  contract.EvidenceDoc
		want float64
	}{
		{"bare http", contract.EvidenceDoc{Source: contract.Source{URL: "http://blog.example.com/x"}}, 0.35},
		{"https only", contract.EvidenceDoc{Source: contract.Source{URL: "https://blog.example.com/x"}}, 0.45},
		{"https org", contract.EvidenceDoc{Source: contract.Source{URL: "https://foo.org/x"}}, 0.5},
		// Every positive signal: 0.35 + https 0.10 + .gov 0.15 + people 0.15
		// + date 0.10 + length 0.10 = 0.95. That is the heuristic's ceiling;
		// the clamp to 1.0 is defensive, not reachable.
		{"gov with everything", contract.EvidenceDoc{
			Source: contract.Source{URL: "https://nist.gov/x"}, People: []string{"A"}, PublishedAt: "2026", Text: strings.Repeat("x", 2000),
		}, 0.95},
		{"wayback penalty", contract.EvidenceDoc{Source: contract.Source{URL: "https://a.example/x", Via: "wayback"}}, 0.4},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			doc := c.doc
			if got := heuristicValidity(&doc); got != c.want {
				t.Fatalf("heuristicValidity() = %v, want %v", got, c.want)
			}
		})
	}
}
