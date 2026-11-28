package discovery

import (
	"context"
	"reflect"
	"testing"

	"github.com/scheff-of-staff/scheff-forager/internal/contract"
)

func TestSeeds_Name(t *testing.T) {
	if got := NewSeeds().Name(); got != "seeds" {
		t.Fatalf("Name() = %q", got)
	}
}

func TestSeeds_Discover(t *testing.T) {
	req := contract.GatherRequest{
		ID:        "j",
		Directive: "x",
		Seeds: []string{
			"https://example.org/a",
			"https://example.org/a",     // dup
			"http://example.org/b?x=1",  // http is fine
			"https://",                  // no host → dropped
			"javascript:alert(1)",       // wrong scheme → dropped
			"  https://example.org/c  ", // trimmed
		},
	}
	got, err := NewSeeds().Discover(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	want := []Candidate{
		{URL: "https://example.org/a", Provider: "seeds"},
		{URL: "http://example.org/b?x=1", Provider: "seeds"},
		{URL: "https://example.org/c", Provider: "seeds"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Discover() =\n%+v\nwant\n%+v", got, want)
	}
}

func TestSeeds_DiscoverEmpty(t *testing.T) {
	got, err := NewSeeds().Discover(context.Background(), contract.GatherRequest{ID: "j", Directive: "x"})
	if err != nil || got != nil {
		t.Fatalf("empty seeds should yield (nil, nil), got (%v, %v)", got, err)
	}
}
