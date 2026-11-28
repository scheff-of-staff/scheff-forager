package process

import (
	"bytes"
	"context"
	"html"
	"net/url"
	"path"
	"regexp"
	"strings"

	"github.com/scheff-of-staff/scheff-forager/internal/contract"
)

// MaxText caps EvidenceDoc.Text. 64 KiB is plenty for a cheap-model
// pass and keeps result payloads bounded even for a 500-doc run.
const MaxText = 64 * 1024

// Extract turns fetched bytes into Title / Text / People /
// PublishedAt and a sniffed MIME. Stdlib-only, regex-based: good
// enough for G0 and keeps the dependency list empty. A tolerant HTML
// parser can replace the internals later without touching the
// contract.
type Extract struct{}

// NewExtract returns the extract processor.
func NewExtract() *Extract { return &Extract{} }

// Name implements Processor.
func (*Extract) Name() string { return "extract" }

var (
	reTitle     = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	reDropBlock = regexp.MustCompile(`(?is)<(script|style|noscript|svg|template|iframe)\b[^>]*>.*?</\s*(script|style|noscript|svg|template|iframe)\s*>`)
	reComment   = regexp.MustCompile(`(?s)<!--.*?-->`)
	reBlockTag  = regexp.MustCompile(`(?i)</?(p|div|br|li|ul|ol|h[1-6]|tr|td|th|section|article|header|footer|blockquote|pre|table)\b[^>]*>`)
	reTag       = regexp.MustCompile(`(?s)<[^>]+>`)
	reSpaces    = regexp.MustCompile(`[ \t\r\f\v]+`)
	reNewlines  = regexp.MustCompile(`\n{3,}`)

	// People: <meta name="author" content="..."> and the Open Graph /
	// schema.org variants, <a rel="author">Name</a>, and the common
	// class="byline"/"author" element. Each is UNTRUSTED text.
	reMetaAuthor  = regexp.MustCompile(`(?is)<meta\s+(?:[^>]*?\b(?:name|property|itemprop)\s*=\s*["'](?:author|article:author|og:article:author|dc\.creator)["'][^>]*?\bcontent\s*=\s*["']([^"']+)["']|[^>]*?\bcontent\s*=\s*["']([^"']+)["'][^>]*?\b(?:name|property|itemprop)\s*=\s*["'](?:author|article:author|og:article:author|dc\.creator)["'])[^>]*>`)
	reRelAuthor   = regexp.MustCompile(`(?is)<a\b[^>]*\brel\s*=\s*["']author["'][^>]*>(.*?)</a>`)
	reBylineClass = regexp.MustCompile(`(?is)<(?:span|div|p|a)\b[^>]*\bclass\s*=\s*["'][^"']*\b(?:byline|author-name|author)\b[^"']*["'][^>]*>(.*?)</(?:span|div|p|a)>`)

	// Published: article:published_time, datePublished, plain "date"
	// meta, and the first <time datetime=...>.
	reMetaDate = regexp.MustCompile(`(?is)<meta\s+(?:[^>]*?\b(?:property|name|itemprop)\s*=\s*["'](?:article:published_time|datePublished|date|dc\.date|pubdate|publish-date|publication_date)["'][^>]*?\bcontent\s*=\s*["']([^"']+)["']|[^>]*?\bcontent\s*=\s*["']([^"']+)["'][^>]*?\b(?:property|name|itemprop)\s*=\s*["'](?:article:published_time|datePublished|date|dc\.date|pubdate|publish-date|publication_date)["'])[^>]*>`)
	reTimeTag  = regexp.MustCompile(`(?is)<time\b[^>]*\bdatetime\s*=\s*["']([^"']+)["']`)
)

// Process implements Processor.
func (*Extract) Process(_ context.Context, in Input, doc *contract.EvidenceDoc) error {
	if in.Raw == nil {
		return nil
	}
	body := in.Raw.Body
	mt := strings.ToLower(in.Raw.MIME)

	switch {
	case bytes.HasPrefix(body, []byte("%PDF-")):
		// PDF text extraction is a dedicated processor (later phase).
		// Record what we know and leave Text empty so scorers skip the
		// model call rather than summarizing binary noise.
		doc.MIME = "application/pdf"
		if doc.Title == "" {
			doc.Title = titleFromURL(in.Raw.FinalURL, in.Raw.URL)
		}
		return nil
	case mt == "text/markdown" || strings.HasSuffix(strings.ToLower(urlPath(in.Raw.FinalURL)), ".md"):
		doc.MIME = "text/markdown"
		doc.Text = capText(normalizeWhitespace(string(body)))
		if doc.Title == "" {
			doc.Title = firstMarkdownHeading(doc.Text)
		}
		if doc.Title == "" {
			doc.Title = titleFromURL(in.Raw.FinalURL, in.Raw.URL)
		}
		return nil
	case mt == "text/plain":
		doc.MIME = "text/plain"
		doc.Text = capText(normalizeWhitespace(string(body)))
		if doc.Title == "" {
			doc.Title = titleFromURL(in.Raw.FinalURL, in.Raw.URL)
		}
		return nil
	}

	// Default: treat as HTML (covers text/html, xhtml, and servers that
	// lie about Content-Type).
	doc.MIME = "text/html"
	s := string(body)

	if doc.Title == "" {
		if m := reTitle.FindStringSubmatch(s); m != nil {
			doc.Title = cleanInline(m[1])
		}
	}
	if doc.Title == "" {
		doc.Title = titleFromURL(in.Raw.FinalURL, in.Raw.URL)
	}

	if len(doc.People) == 0 {
		doc.People = extractPeople(s)
	}
	if doc.PublishedAt == "" {
		doc.PublishedAt = extractPublished(s)
	}

	text := reComment.ReplaceAllString(s, " ")
	text = reDropBlock.ReplaceAllString(text, " ")
	text = reBlockTag.ReplaceAllString(text, "\n")
	text = reTag.ReplaceAllString(text, " ")
	text = html.UnescapeString(text)
	doc.Text = capText(normalizeWhitespace(text))
	return nil
}

func cleanInline(s string) string {
	s = reTag.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	s = strings.TrimSpace(reSpaces.ReplaceAllString(strings.ReplaceAll(s, "\n", " "), " "))
	return s
}

func normalizeWhitespace(s string) string {
	s = strings.ReplaceAll(s, " ", " ")
	s = reSpaces.ReplaceAllString(s, " ")
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = strings.TrimSpace(lines[i])
	}
	s = strings.Join(lines, "\n")
	s = reNewlines.ReplaceAllString(s, "\n\n")
	return strings.TrimSpace(s)
}

func capText(s string) string {
	if len(s) <= MaxText {
		return s
	}
	cut := s[:MaxText]
	if i := strings.LastIndexByte(cut, '\n'); i > MaxText/2 {
		cut = cut[:i]
	}
	return cut + "\n…"
}

func urlPath(u string) string {
	p, err := url.Parse(u)
	if err != nil {
		return ""
	}
	return p.Path
}

func titleFromURL(urls ...string) string {
	for _, u := range urls {
		p, err := url.Parse(u)
		if err != nil || p.Host == "" {
			continue
		}
		base := path.Base(p.Path)
		if base == "/" || base == "." || base == "" {
			return p.Host
		}
		base = strings.TrimSuffix(base, path.Ext(base))
		base = strings.NewReplacer("-", " ", "_", " ").Replace(base)
		if strings.TrimSpace(base) == "" {
			return p.Host
		}
		return base
	}
	return ""
}

func firstMarkdownHeading(md string) string {
	for _, line := range strings.Split(md, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "#") {
			return strings.TrimSpace(strings.TrimLeft(line, "# "))
		}
	}
	return ""
}

func extractPeople(s string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(raw string) {
		name := cleanInline(raw)
		name = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(name, "By "), "by "))
		name = strings.Trim(name, " ,;|")
		if name == "" || len(name) > 80 || strings.Contains(name, "http") {
			return
		}
		key := strings.ToLower(name)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, name)
	}
	for _, m := range reMetaAuthor.FindAllStringSubmatch(s, 10) {
		if m[1] != "" {
			add(m[1])
		} else if m[2] != "" {
			add(m[2])
		}
	}
	for _, m := range reRelAuthor.FindAllStringSubmatch(s, 10) {
		add(m[1])
	}
	for _, m := range reBylineClass.FindAllStringSubmatch(s, 5) {
		add(m[1])
	}
	if len(out) > 10 {
		out = out[:10]
	}
	return out
}

func extractPublished(s string) string {
	if m := reMetaDate.FindStringSubmatch(s); m != nil {
		if m[1] != "" {
			return strings.TrimSpace(m[1])
		}
		if m[2] != "" {
			return strings.TrimSpace(m[2])
		}
	}
	if m := reTimeTag.FindStringSubmatch(s); m != nil {
		return strings.TrimSpace(m[1])
	}
	return ""
}
