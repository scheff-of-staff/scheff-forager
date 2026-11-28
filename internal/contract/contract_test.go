package contract

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestValidate_RequiredFields(t *testing.T) {
	cases := []struct {
		name string
		req  GatherRequest
		want string // substring of the error, "" for success
	}{
		{"missing id", GatherRequest{Directive: "x", Seeds: []string{"https://a"}}, "id is required"},
		{"missing directive", GatherRequest{ID: "j", Seeds: []string{"https://a"}}, "directive is required"},
		{"no queries or seeds", GatherRequest{ID: "j", Directive: "x"}, "at least one of"},
		{"non-http seed", GatherRequest{ID: "j", Directive: "x", Seeds: []string{"ftp://a"}}, "not http(s)"},
		{"bad callback", GatherRequest{ID: "j", Directive: "x", Seeds: []string{"https://a"}, Callback: "nope"}, "callback must be"},
		{"ok with seeds", GatherRequest{ID: "j", Directive: "x", Seeds: []string{"https://a"}}, ""},
		{"ok with queries", GatherRequest{ID: "j", Directive: "x", Queries: []string{"q"}}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := c.req.Validate()
			if c.want == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error = %v, want containing %q", err, c.want)
			}
		})
	}
}

func TestValidate_DefaultsAndClamps(t *testing.T) {
	r := GatherRequest{
		ID:        "  j  ",
		Directive: "  what  ",
		Seeds:     []string{" https://a ", "https://a", "", "https://b"},
		Queries:   []string{"", "q1", "q1"},
		Scope:     Scope{MaxDocs: 10_000, TimeWindowDays: -3},
		Providers: []string{"seeds", "seeds", " tavily "},
	}
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
	if r.ID != "j" || r.Directive != "what" {
		t.Fatalf("trim failed: %q %q", r.ID, r.Directive)
	}
	if !reflect.DeepEqual(r.Seeds, []string{"https://a", "https://b"}) {
		t.Fatalf("seeds = %v", r.Seeds)
	}
	if !reflect.DeepEqual(r.Queries, []string{"q1"}) {
		t.Fatalf("queries = %v", r.Queries)
	}
	if r.Scope.MaxDocs != MaxMaxDocs {
		t.Fatalf("MaxDocs clamp = %d", r.Scope.MaxDocs)
	}
	if r.Scope.MaxFetchBytes != DefaultMaxFetchBytes {
		t.Fatalf("MaxFetchBytes default = %d", r.Scope.MaxFetchBytes)
	}
	if r.Scope.TimeWindowDays != 0 {
		t.Fatalf("TimeWindowDays clamp = %d", r.Scope.TimeWindowDays)
	}
	if !reflect.DeepEqual(r.Providers, []string{"seeds", "tavily"}) {
		t.Fatalf("providers = %v", r.Providers)
	}

	zero := GatherRequest{ID: "j", Directive: "x", Seeds: []string{"https://a"}}
	if err := zero.Validate(); err != nil {
		t.Fatal(err)
	}
	if zero.Scope.MaxDocs != DefaultMaxDocs {
		t.Fatalf("MaxDocs default = %d", zero.Scope.MaxDocs)
	}
}

func TestEvidenceDoc_JSONRoundTrip(t *testing.T) {
	in := GatherResult{
		ID: "job-1",
		Docs: []EvidenceDoc{{
			ID:          DocID("https://example.org/a"),
			Source:      Source{Provider: "seeds", URL: "https://example.org/a", Via: "direct", FetchedAt: time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)},
			Title:       "A",
			MIME:        "text/html",
			Text:        "body",
			Summary:     "sum",
			People:      []string{"Jane Doe"},
			PublishedAt: "2026-01-02",
			Weight:      0.7,
			Validity:    0.8,
		}},
		Errors: []GatherError{{URL: "https://x", Stage: "fetch", Message: "HTTP 403"}},
		Stats:  Stats{Discovered: 2, Fetched: 1, Processed: 1, Skipped: 0, ElapsedMS: 12},
	}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out GatherResult
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(in, out) {
		t.Fatalf("round trip mismatch:\n in=%+v\nout=%+v", in, out)
	}
	// Wire names are part of the contract — pin a few.
	for _, key := range []string{`"fetched_at"`, `"published_at"`, `"elapsed_ms"`, `"max_docs"`} {
		if key == `"max_docs"` {
			continue // not on result
		}
		if !strings.Contains(string(b), key) {
			t.Fatalf("expected wire key %s in %s", key, b)
		}
	}
}

func TestDocID_StableAndTrimmed(t *testing.T) {
	a := DocID("https://example.org/a")
	b := DocID("  https://example.org/a  ")
	if a != b {
		t.Fatalf("DocID should trim: %s != %s", a, b)
	}
	if len(a) != 64 {
		t.Fatalf("DocID should be hex sha256 (64 chars), got %d", len(a))
	}
	if a == DocID("https://example.org/b") {
		t.Fatal("different URLs must not collide")
	}
}

func TestValidate_RawMIME(t *testing.T) {
	r := GatherRequest{ID: "j", Directive: "x", Seeds: []string{"https://a"},
		RawMIME: []string{" application/pdf ", "application/pdf", ""}}
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r.RawMIME, []string{"application/pdf"}) {
		t.Fatalf("raw_mime = %v", r.RawMIME)
	}
	if !r.WantsRaw("application/pdf") || r.WantsRaw("text/html") {
		t.Fatal("WantsRaw wrong")
	}
	for _, bad := range []string{"text/html", "*/*", "application/PDF"} {
		r := GatherRequest{ID: "j", Directive: "x", Seeds: []string{"https://a"}, RawMIME: []string{bad}}
		if err := r.Validate(); err == nil {
			t.Errorf("raw_mime %q accepted", bad)
		}
	}
	none := GatherRequest{ID: "j", Directive: "x", Seeds: []string{"https://a"}}
	if err := none.Validate(); err != nil || none.WantsRaw("application/pdf") {
		t.Fatalf("default should want no raw bytes: %v", err)
	}
}

func TestValidate_MaxFetchBytesClamp(t *testing.T) {
	r := GatherRequest{ID: "j", Directive: "x", Seeds: []string{"https://a"}, Scope: Scope{MaxFetchBytes: 1 << 40}}
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
	if r.Scope.MaxFetchBytes != MaxMaxFetchBytes {
		t.Fatalf("MaxFetchBytes clamp = %d", r.Scope.MaxFetchBytes)
	}
	if MaxMaxFetchBytes < 30*1024*1024 {
		t.Fatalf("cap %d is below the 30 MiB PDF budget", MaxMaxFetchBytes)
	}
}

func TestEvidenceDoc_RawWireShape(t *testing.T) {
	d := EvidenceDoc{ID: "x", MIME: "application/pdf", Raw: []byte("%PDF-1.7 bytes"), Truncated: false}
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"raw":"JVBERi0xLjcgYnl0ZXM="`) {
		t.Fatalf("raw not base64 on the wire: %s", b)
	}
	if strings.Contains(string(b), `"truncated"`) {
		t.Fatalf("truncated:false should be omitted: %s", b)
	}
	plain, _ := json.Marshal(EvidenceDoc{ID: "y"})
	if strings.Contains(string(plain), `"raw"`) {
		t.Fatalf("empty raw should be omitted: %s", plain)
	}
}
