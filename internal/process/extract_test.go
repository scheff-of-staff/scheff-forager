package process

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/scheff-of-staff/scheff-forager/internal/contract"
	"github.com/scheff-of-staff/scheff-forager/internal/fetch"
)

func run(t *testing.T, raw *fetch.Result) *contract.EvidenceDoc {
	t.Helper()
	doc := &contract.EvidenceDoc{}
	if err := NewExtract().Process(context.Background(), Input{Directive: "d", Raw: raw}, doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func TestExtract_HTML(t *testing.T) {
	page := `<!doctype html><html><head>
<title> Entanglement &amp; Swapping — Lab Notes </title>
<meta name="author" content="Jane Doe">
<meta property="article:published_time" content="2026-03-04T10:00:00Z">
<style>.x{color:red}</style>
<script>alert("ignore me")</script>
</head><body>
<div class="byline">By Jane Doe</div>
<a rel="author" href="/people/bob">Bob Smith</a>
<h1>Heading</h1>
<p>First&nbsp;paragraph with <b>bold</b> text.</p>
<p>Second paragraph.</p>
<!-- a comment -->
</body></html>`
	doc := run(t, &fetch.Result{URL: "https://x.example/a", FinalURL: "https://x.example/a", MIME: "text/html", Body: []byte(page)})
	if doc.MIME != "text/html" {
		t.Fatalf("MIME = %q", doc.MIME)
	}
	if doc.Title != "Entanglement & Swapping — Lab Notes" {
		t.Fatalf("Title = %q", doc.Title)
	}
	if !reflect.DeepEqual(doc.People, []string{"Jane Doe", "Bob Smith"}) {
		t.Fatalf("People = %v", doc.People)
	}
	if doc.PublishedAt != "2026-03-04T10:00:00Z" {
		t.Fatalf("PublishedAt = %q", doc.PublishedAt)
	}
	for _, want := range []string{"Heading", "First paragraph with bold text.", "Second paragraph."} {
		if !strings.Contains(doc.Text, want) {
			t.Fatalf("Text missing %q:\n%s", want, doc.Text)
		}
	}
	for _, bad := range []string{"alert(", "color:red", "a comment", "<p>"} {
		if strings.Contains(doc.Text, bad) {
			t.Fatalf("Text should not contain %q:\n%s", bad, doc.Text)
		}
	}
}

func TestExtract_MetaAttributeOrderIndependent(t *testing.T) {
	page := `<html><head><meta content="Ada Lovelace" name="author"><meta content="2024-01-02" property="article:published_time"></head><body>x</body></html>`
	doc := run(t, &fetch.Result{FinalURL: "https://x.example/p", Body: []byte(page)})
	if !reflect.DeepEqual(doc.People, []string{"Ada Lovelace"}) {
		t.Fatalf("People = %v", doc.People)
	}
	if doc.PublishedAt != "2024-01-02" {
		t.Fatalf("PublishedAt = %q", doc.PublishedAt)
	}
}

func TestExtract_PDFMarker(t *testing.T) {
	doc := run(t, &fetch.Result{URL: "https://x.example/report-2026.pdf", FinalURL: "https://x.example/report-2026.pdf", MIME: "application/octet-stream", Body: []byte("%PDF-1.7 binary...")})
	if doc.MIME != "application/pdf" {
		t.Fatalf("MIME = %q", doc.MIME)
	}
	if doc.Text != "" {
		t.Fatalf("PDF Text should be empty in G0, got %q", doc.Text)
	}
	if doc.Title != "report 2026" {
		t.Fatalf("Title = %q", doc.Title)
	}
}

func TestExtract_Markdown(t *testing.T) {
	md := "# My Notes\n\nSome   text here.\n\n\n\n\nMore."
	doc := run(t, &fetch.Result{FinalURL: "https://x.example/notes.md", MIME: "text/plain", Body: []byte(md)})
	if doc.MIME != "text/markdown" {
		t.Fatalf("MIME = %q", doc.MIME)
	}
	if doc.Title != "My Notes" {
		t.Fatalf("Title = %q", doc.Title)
	}
	if doc.Text != "# My Notes\n\nSome text here.\n\nMore." {
		t.Fatalf("Text = %q", doc.Text)
	}
}

func TestExtract_PlainText(t *testing.T) {
	doc := run(t, &fetch.Result{FinalURL: "https://x.example/", MIME: "text/plain", Body: []byte("just   words")})
	if doc.MIME != "text/plain" || doc.Text != "just words" {
		t.Fatalf("got %q / %q", doc.MIME, doc.Text)
	}
	if doc.Title != "x.example" {
		t.Fatalf("Title fallback = %q", doc.Title)
	}
}

func TestExtract_TitleFallbackFromURL(t *testing.T) {
	doc := run(t, &fetch.Result{FinalURL: "https://x.example/posts/why-crispr-misses", Body: []byte("<html><body>no title</body></html>")})
	if doc.Title != "why crispr misses" {
		t.Fatalf("Title = %q", doc.Title)
	}
}

func TestExtract_CapsText(t *testing.T) {
	big := "<html><body>" + strings.Repeat("word ", MaxText) + "</body></html>"
	doc := run(t, &fetch.Result{FinalURL: "https://x.example/big", Body: []byte(big)})
	if len(doc.Text) > MaxText+4 {
		t.Fatalf("Text not capped: %d", len(doc.Text))
	}
	if !strings.HasSuffix(doc.Text, "…") {
		t.Fatal("capped text should end with an ellipsis marker")
	}
}

func TestExtract_NilRawIsNoop(t *testing.T) {
	doc := &contract.EvidenceDoc{Title: "keep"}
	if err := NewExtract().Process(context.Background(), Input{}, doc); err != nil || doc.Title != "keep" {
		t.Fatalf("nil raw should be a no-op, got err=%v title=%q", err, doc.Title)
	}
}
