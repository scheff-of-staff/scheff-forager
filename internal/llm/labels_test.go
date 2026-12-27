package llm

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Usage labels ride the context into the one place forager talks to a
// model, and leave as the gateway's headers: x-litellm-tags and
// x-litellm-session-id. Without labels, neither header is sent.

type seen struct {
	tags, session string
	body          string
}

func modelServer(t *testing.T) (*LiteLLM, *[]seen) {
	t.Helper()
	var calls []seen
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		calls = append(calls, seen{tags: r.Header.Get("x-litellm-tags"), session: r.Header.Get("x-litellm-session-id"), body: string(b)})
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{\"ok\":true}"}}]}`)
	}))
	t.Cleanup(srv.Close)
	c := NewLiteLLM(srv.URL, "sk-test", "")
	c.HTTP = srv.Client()
	return c, &calls
}

func TestCompleteJSON_SendsTheLabelsAsGatewayHeaders(t *testing.T) {
	c, calls := modelServer(t)
	ctx := WithLabels(context.Background(), Labels{Tags: []string{"service:forager", "kind:research", "project:solar-panels", "stage:gather-score"}, Session: "research/solar-panels/20261226T100000Z"})
	if _, err := c.CompleteJSON(ctx, "sys", "user", 100); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 {
		t.Fatalf("calls = %d", len(*calls))
	}
	got := (*calls)[0]
	if got.tags != "service:forager,kind:research,project:solar-panels,stage:gather-score" {
		t.Errorf("x-litellm-tags = %q", got.tags)
	}
	if got.session != "research/solar-panels/20261226T100000Z" {
		t.Errorf("x-litellm-session-id = %q", got.session)
	}
	// The labels are headers, not body: a body field would reach the model.
	if strings.Contains(got.body, "solar-panels") || strings.Contains(got.body, "tags") {
		t.Errorf("labels leaked into the request body: %s", got.body)
	}
}

func TestCompleteJSON_SendsNoLabelHeadersWithoutLabels(t *testing.T) {
	c, calls := modelServer(t)
	if _, err := c.CompleteJSON(context.Background(), "sys", "user", 100); err != nil {
		t.Fatal(err)
	}
	got := (*calls)[0]
	if got.tags != "" || got.session != "" {
		t.Errorf("headers without labels: tags=%q session=%q", got.tags, got.session)
	}
	// Tags alone, no session: only the tags header.
	ctx := WithLabels(context.Background(), Labels{Tags: []string{"service:forager"}})
	if _, err := c.CompleteJSON(ctx, "sys", "user", 100); err != nil {
		t.Fatal(err)
	}
	got = (*calls)[1]
	if got.tags != "service:forager" || got.session != "" {
		t.Errorf("tags only: tags=%q session=%q", got.tags, got.session)
	}
}

func TestLabelsFrom_ReadsBackWhatWasSet(t *testing.T) {
	if l := LabelsFrom(context.Background()); len(l.Tags) != 0 || l.Session != "" {
		t.Errorf("labels on a bare context: %+v", l)
	}
	want := Labels{Tags: []string{"kind:research"}, Session: "research/x/1"}
	got := LabelsFrom(WithLabels(context.Background(), want))
	if strings.Join(got.Tags, ",") != "kind:research" || got.Session != "research/x/1" {
		t.Errorf("got %+v, want %+v", got, want)
	}
	// Labels set later replace, not append: a nested call relabels wholesale.
	inner := LabelsFrom(WithLabels(WithLabels(context.Background(), want), Labels{Session: "s2"}))
	if len(inner.Tags) != 0 || inner.Session != "s2" {
		t.Errorf("nested labels = %+v, want only the inner ones", inner)
	}
}
