package auth

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

const (
	runnerTok = "runner-token-0123456789"
	writerTok = "writer-token-9876543210"
)

func mustParse(t *testing.T, tokens, legacy, limits string) *Callers {
	t.Helper()
	c, err := Parse(tokens, legacy, limits, false)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestParseNamedTokens(t *testing.T) {
	c := mustParse(t, " runner="+runnerTok+" , writer="+writerTok+" ", "", "")
	if got := c.Names(); !reflect.DeepEqual(got, []string{"runner", "writer"}) {
		t.Fatalf("names = %v", got)
	}
}

func TestParseRejects(t *testing.T) {
	cases := map[string][3]string{
		"nothing configured":   {"", "", ""},
		"short token":          {"runner=short", "", ""},
		"no name":              {"=" + runnerTok, "", ""},
		"bad name":             {"Runner!=" + runnerTok, "", ""},
		"no equals":            {runnerTok, "", ""},
		"duplicate name":       {"runner=" + runnerTok + ",runner=" + writerTok, "", ""},
		"duplicate token":      {"runner=" + runnerTok + ",writer=" + runnerTok, "", ""},
		"legacy reuses named":  {"runner=" + runnerTok, runnerTok, ""},
		"limit unknown caller": {"runner=" + runnerTok, "", "writer=seeds"},
		"limit empty list":     {"runner=" + runnerTok, "", "runner="},
		"limit malformed":      {"runner=" + runnerTok, "", "runner"},
		"limit duplicated":     {"runner=" + runnerTok, "", "runner=seeds;runner=tavily"},
		"reserved name":        {"default=" + runnerTok, "", ""},
	}
	for name, in := range cases {
		if _, err := Parse(in[0], in[1], in[2], false); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestParseErrorsNeverEchoTokens(t *testing.T) {
	_, err := Parse("runner="+runnerTok+",writer="+runnerTok, "", "", false)
	if err == nil || strings.Contains(err.Error(), runnerTok) {
		t.Fatalf("err = %v", err)
	}
}

func TestLegacyTokenIsDefaultCaller(t *testing.T) {
	c := mustParse(t, "", "old-shared-token", "")
	got, ok := c.Authenticate("old-shared-token")
	if !ok || got.Name != "default" || got.Token != "old-shared-token" {
		t.Fatalf("got %+v ok %v", got, ok)
	}
}

func TestLegacyAlongsideNamed(t *testing.T) {
	c := mustParse(t, "writer="+writerTok, "old-shared-token", "writer=seeds")
	if got, ok := c.Authenticate(writerTok); !ok || got.Name != "writer" {
		t.Fatalf("writer: %+v %v", got, ok)
	}
	if got, ok := c.Authenticate("old-shared-token"); !ok || got.Name != "default" || got.Providers != nil {
		t.Fatalf("legacy: %+v %v", got, ok)
	}
}

func TestAuthenticate(t *testing.T) {
	c := mustParse(t, "runner="+runnerTok+",writer="+writerTok, "", "")
	if got, ok := c.Authenticate(writerTok); !ok || got.Name != "writer" {
		t.Fatalf("writer: %+v %v", got, ok)
	}
	for _, bad := range []string{"", "nope", runnerTok + "x", runnerTok[:len(runnerTok)-1], strings.ToUpper(runnerTok)} {
		if _, ok := c.Authenticate(bad); ok {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestAllowNoTokenOnlyWhenNothingConfigured(t *testing.T) {
	c, err := Parse("", "", "", true)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := c.Authenticate("")
	if !ok || got.Name != "anonymous" || got.Providers != nil {
		t.Fatalf("anonymous: %+v %v", got, ok)
	}
	// With tokens configured, allowNone must not open a back door.
	c = mustParseAllow(t, "runner="+runnerTok)
	if _, ok := c.Authenticate(""); ok {
		t.Fatal("empty header accepted while tokens are configured")
	}
}

func mustParseAllow(t *testing.T, tokens string) *Callers {
	t.Helper()
	c, err := Parse(tokens, "", "", true)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestProviderLimits(t *testing.T) {
	c := mustParse(t, "runner="+runnerTok+",writer="+writerTok, "", " writer = seeds ")
	enabled := []string{"seeds", "tavily"}
	writer, _ := c.Authenticate(writerTok)
	runner, _ := c.Authenticate(runnerTok)

	// Unrestricted caller: request passes through unchanged.
	for _, req := range [][]string{nil, {"tavily"}, {"seeds", "tavily"}} {
		got, err := runner.Allow(req, enabled)
		if err != nil || !reflect.DeepEqual(got, req) {
			t.Errorf("runner %v → %v %v", req, got, err)
		}
	}
	// Restricted caller: an empty request means "my providers".
	if got, err := writer.Allow(nil, enabled); err != nil || !reflect.DeepEqual(got, []string{"seeds"}) {
		t.Fatalf("writer default → %v %v", got, err)
	}
	if got, err := writer.Allow([]string{" Seeds "}, enabled); err != nil || !reflect.DeepEqual(got, []string{"seeds"}) {
		t.Fatalf("writer seeds → %v %v", got, err)
	}
	for _, req := range [][]string{{"tavily"}, {"seeds", "tavily"}} {
		_, err := writer.Allow(req, enabled)
		var fe *ForbiddenError
		if !errors.As(err, &fe) || fe.Provider != "tavily" || fe.Caller != "writer" {
			t.Errorf("writer %v → %v", req, err)
		}
	}
}

func TestProviderLimitMultiple(t *testing.T) {
	c := mustParse(t, "runner="+runnerTok, "", "runner=seeds,tavily")
	runner, _ := c.Authenticate(runnerTok)
	got, err := runner.Allow(nil, []string{"seeds", "tavily"})
	if err != nil || !reflect.DeepEqual(got, []string{"seeds", "tavily"}) {
		t.Fatalf("→ %v %v", got, err)
	}
}

func TestProviderLimitIntersectsEnabled(t *testing.T) {
	c := mustParse(t, "writer="+writerTok, "", "writer=seeds,tavily")
	writer, _ := c.Authenticate(writerTok)
	got, err := writer.Allow(nil, []string{"seeds"})
	if err != nil || !reflect.DeepEqual(got, []string{"seeds"}) {
		t.Fatalf("→ %v %v", got, err)
	}
	if _, err := writer.Allow(nil, []string{"rss"}); err == nil {
		t.Fatal("no usable provider should be an error")
	}
}

func TestCheckLimitsAgainstEnabled(t *testing.T) {
	c := mustParse(t, "writer="+writerTok, "", "writer=seeds,typo")
	if err := c.CheckProviders([]string{"seeds", "tavily"}); err == nil || !strings.Contains(err.Error(), "typo") {
		t.Fatalf("err = %v", err)
	}
	ok := mustParse(t, "writer="+writerTok, "", "writer=seeds")
	if err := ok.CheckProviders([]string{"seeds", "tavily"}); err != nil {
		t.Fatal(err)
	}
}
