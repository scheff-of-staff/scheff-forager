package contract

import (
	"strings"
	"testing"
)

// A caller may label a gather request with usage tags and a session so
// the model calls forager makes for it are attributed to the caller's
// project at the gateway (Scheff contracts, "Usage labels"). The labels
// travel as HTTP headers, so anything a header cannot carry is refused
// before it is sent.

func labelled(tags []string, session string) GatherRequest {
	return GatherRequest{ID: "job", Directive: "what", Seeds: []string{"https://a/1"}, Tags: tags, Session: session}
}

func TestValidate_AcceptsUsageLabels(t *testing.T) {
	r := labelled([]string{"kind:research", "project:solar-panels", "owner:operator"}, "research/solar-panels/20261226T100000Z")
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(r.Tags, ","); got != "kind:research,project:solar-panels,owner:operator" {
		t.Errorf("tags = %q", got)
	}
	if r.Session != "research/solar-panels/20261226T100000Z" {
		t.Errorf("session = %q", r.Session)
	}
}

func TestValidate_LabelsAreOptional(t *testing.T) {
	r := labelled(nil, "")
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(r.Tags) != 0 || r.Session != "" {
		t.Errorf("labels invented: %q %q", r.Tags, r.Session)
	}
}

func TestValidate_TidiesTags(t *testing.T) {
	r := labelled([]string{" kind:research ", "", "kind:research", "project:x"}, "")
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(r.Tags, ","); got != "kind:research,project:x" {
		t.Errorf("tags = %q, want trimmed and deduped", got)
	}
}

func TestValidate_RefusesTagsAHeaderCannotCarry(t *testing.T) {
	for name, tag := range map[string]string{
		"no key":       "research",
		"empty value":  "kind:",
		"empty key":    ":research",
		"space":        "project:solar panels",
		"comma":        "kind:a,b",
		"newline":      "kind:a\nb",
		"upper key":    "Kind:research",
		"long value":   "project:" + strings.Repeat("a", 65),
		"two colons":   "kind:a:b",
		"quote":        "kind:\"a\"",
		"unicode dash": "kind:a\u2013b",
	} {
		r := labelled([]string{tag}, "")
		if err := r.Validate(); err == nil || !strings.Contains(err.Error(), "tags") {
			t.Errorf("%s (%q): err = %v, want a tags error", name, tag, err)
		}
	}
}

func TestValidate_RefusesTooManyTags(t *testing.T) {
	tags := make([]string, 0, MaxTags+1)
	for i := 0; i <= MaxTags; i++ {
		tags = append(tags, "k"+string(rune('a'+i%26))+":v"+strings.Repeat("x", i))
	}
	r := labelled(tags, "")
	if err := r.Validate(); err == nil || !strings.Contains(err.Error(), "tags") {
		t.Fatalf("err = %v, want a tags error for %d tags", err, len(tags))
	}
	r = labelled(tags[:MaxTags], "")
	if err := r.Validate(); err != nil {
		t.Fatalf("%d tags refused: %v", MaxTags, err)
	}
}

func TestValidate_RefusesASessionAHeaderCannotCarry(t *testing.T) {
	for name, s := range map[string]string{
		"space":   "research/a b",
		"newline": "research/a\nb",
		"long":    strings.Repeat("a", 129),
		"colon":   "research:a",
		"quote":   "\"a\"",
	} {
		r := labelled(nil, s)
		if err := r.Validate(); err == nil || !strings.Contains(err.Error(), "session") {
			t.Errorf("%s (%q): err = %v, want a session error", name, s, err)
		}
	}
	r := labelled(nil, "  research/solar-panels/1  ")
	if err := r.Validate(); err != nil || r.Session != "research/solar-panels/1" {
		t.Errorf("session not trimmed: %q, %v", r.Session, err)
	}
}
