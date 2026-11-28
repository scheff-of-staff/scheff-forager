package fetch

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// newServer wires a single handler that routes on path prefix so one
// server can play origin AND Wayback Machine. A raw HandlerFunc (not
// ServeMux) is used because wayback-style paths embed a full URL
// ("/wayback/http://host/x") and ServeMux would clean/redirect them.
func newServer(t *testing.T) (*httptest.Server, *int) {
	t.Helper()
	waybackHits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case strings.HasPrefix(p, "/wayback/"):
			waybackHits++
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte("<html><title>archived</title><body>archived copy</body></html>"))
		case p == "/ok":
			w.Header().Set("Content-Type", "text/html; charset=UTF-8")
			_, _ = w.Write([]byte("<html><title>ok</title><body>hello</body></html>"))
		case p == "/redir":
			http.Redirect(w, r, "/ok", http.StatusFound)
		case p == "/blocked":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("blocked"))
		case p == "/missing":
			w.WriteHeader(http.StatusNotFound)
		case p == "/big":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte(strings.Repeat("x", 5000)))
		case p == "/cf":
			// Bot-management style: refuses the browser disguise
			// (Sec-Fetch-* from a non-browser client), serves a plain
			// client.
			if r.Header.Get("Sec-Fetch-Mode") != "" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.Header().Set("Content-Type", "application/pdf")
			_, _ = w.Write([]byte("%PDF-1.7 plain ok"))
		case p == "/down":
			w.WriteHeader(http.StatusServiceUnavailable)
		case p == "/ua":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte(r.Header.Get("User-Agent")))
		default:
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &waybackHits
}

func TestHTTP_DirectSuccess(t *testing.T) {
	srv, hits := newServer(t)
	f := NewHTTP(true, true)
	f.WaybackBase = srv.URL + "/wayback/"
	res, err := f.Fetch(context.Background(), srv.URL+"/ok", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if res.Via != "direct" || res.Status != 200 || res.MIME != "text/html" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if !strings.Contains(string(res.Body), "hello") {
		t.Fatalf("body = %q", res.Body)
	}
	if res.URL != srv.URL+"/ok" || res.FinalURL != srv.URL+"/ok" {
		t.Fatalf("urls: %q %q", res.URL, res.FinalURL)
	}
	if *hits != 0 {
		t.Fatalf("wayback should not be hit on success, got %d", *hits)
	}
}

func TestHTTP_FollowsRedirectAndReportsFinalURL(t *testing.T) {
	srv, _ := newServer(t)
	f := NewHTTP(false, true)
	res, err := f.Fetch(context.Background(), srv.URL+"/redir", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if res.URL != srv.URL+"/redir" {
		t.Fatalf("URL should be the requested url, got %q", res.URL)
	}
	if res.FinalURL != srv.URL+"/ok" {
		t.Fatalf("FinalURL = %q, want /ok", res.FinalURL)
	}
}

func TestHTTP_BlockedFallsBackToWayback(t *testing.T) {
	srv, hits := newServer(t)
	f := NewHTTP(true, true)
	f.WaybackBase = srv.URL + "/wayback/"
	res, err := f.Fetch(context.Background(), srv.URL+"/blocked", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if res.Via != "wayback" {
		t.Fatalf("Via = %q, want wayback", res.Via)
	}
	if res.URL != srv.URL+"/blocked" {
		t.Fatalf("URL should stay the original, got %q", res.URL)
	}
	if !strings.Contains(string(res.Body), "archived copy") {
		t.Fatalf("body = %q", res.Body)
	}
	if *hits != 1 {
		t.Fatalf("wayback hits = %d, want 1", *hits)
	}
}

func TestHTTP_BlockedWithWaybackDisabledReturnsStatusError(t *testing.T) {
	srv, hits := newServer(t)
	f := NewHTTP(false, true)
	_, err := f.Fetch(context.Background(), srv.URL+"/blocked", 1<<20)
	var se *StatusError
	if !errors.As(err, &se) || se.Code != 403 {
		t.Fatalf("err = %v, want StatusError 403", err)
	}
	if *hits != 0 {
		t.Fatalf("wayback hits = %d, want 0", *hits)
	}
}

func TestHTTP_NotFoundDoesNotFallBack(t *testing.T) {
	srv, hits := newServer(t)
	f := NewHTTP(true, true)
	f.WaybackBase = srv.URL + "/wayback/"
	_, err := f.Fetch(context.Background(), srv.URL+"/missing", 1<<20)
	var se *StatusError
	if !errors.As(err, &se) || se.Code != 404 {
		t.Fatalf("err = %v, want StatusError 404", err)
	}
	if *hits != 0 {
		t.Fatalf("404 must not trigger wayback, hits = %d", *hits)
	}
}

func TestHTTP_ByteCapTruncates(t *testing.T) {
	srv, _ := newServer(t)
	f := NewHTTP(false, true)
	res, err := f.Fetch(context.Background(), srv.URL+"/big", 1000)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Body) != 1000 || !res.Truncated {
		t.Fatalf("len=%d truncated=%v", len(res.Body), res.Truncated)
	}
}

func TestHTTP_SendsBrowserUserAgent(t *testing.T) {
	srv, _ := newServer(t)
	f := NewHTTP(false, true)
	res, err := f.Fetch(context.Background(), srv.URL+"/ua", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	ua := string(res.Body)
	if !strings.Contains(ua, "Chrome/") || strings.Contains(strings.ToLower(ua), "forager") {
		t.Fatalf("UA should look like a browser and not self-identify: %q", ua)
	}
}

func TestBlockedShape(t *testing.T) {
	if !BlockedShape(&StatusError{Code: 403}) || !BlockedShape(&StatusError{Code: 503}) {
		t.Fatal("403/503 should be block-shaped")
	}
	if BlockedShape(&StatusError{Code: 404}) || BlockedShape(&StatusError{Code: 401}) {
		t.Fatal("404/401 should not be block-shaped")
	}
	if BlockedShape(nil) {
		t.Fatal("nil is not an error")
	}
	if !BlockedShape(errors.New("dial tcp: connection refused")) {
		t.Fatal("connection refused should be block-shaped")
	}
}

func TestHTTP_BlocksPrivateAddresses(t *testing.T) {
	srv, hits := newServer(t) // listens on 127.0.0.1
	f := NewHTTP(true, false)
	f.WaybackBase = srv.URL + "/wayback/"
	_, err := f.Fetch(context.Background(), srv.URL+"/ok", 1<<20)
	if !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("loopback fetch should be blocked, got %v", err)
	}
	if *hits != 0 {
		t.Fatal("a blocked address must not fall back to wayback")
	}
}

func TestPublicOnly(t *testing.T) {
	blocked := []string{"127.0.0.1:80", "10.1.2.3:80", "172.18.0.4:4000", "192.168.1.1:443", "169.254.169.254:80", "100.101.102.103:443", "[::1]:80", "[fd00::1]:80", "0.0.0.0:80"}
	for _, a := range blocked {
		if err := publicOnly("tcp", a, nil); !errors.Is(err, ErrBlockedAddress) {
			t.Fatalf("%s should be blocked, got %v", a, err)
		}
	}
	for _, a := range []string{"93.184.216.34:443", "[2606:2800:220:1:248:1893:25c8:1946]:443", "100.128.0.1:80"} {
		if err := publicOnly("tcp", a, nil); err != nil {
			t.Fatalf("%s should be allowed, got %v", a, err)
		}
	}
}

func TestHTTP_ForbiddenRetriesPlainBeforeWayback(t *testing.T) {
	srv, hits := newServer(t)
	f := NewHTTP(true, true)
	f.WaybackBase = srv.URL + "/wayback/"
	res, err := f.Fetch(context.Background(), srv.URL+"/cf", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if res.Via != "direct" || string(res.Body) != "%PDF-1.7 plain ok" || res.MIME != "application/pdf" {
		t.Fatalf("res = via %q mime %q body %q", res.Via, res.MIME, res.Body)
	}
	if *hits != 0 {
		t.Fatalf("wayback hits = %d, want 0 (the plain retry should have worked)", *hits)
	}
}

func TestHTTP_PlainRetrySendsNoBrowserHeaders(t *testing.T) {
	var seen []http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Clone())
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(srv.Close)
	f := NewHTTP(false, true)
	if _, err := f.Fetch(context.Background(), srv.URL+"/x", 1<<20); err == nil {
		t.Fatal("expected an error")
	}
	if len(seen) != 2 {
		t.Fatalf("origin requests = %d, want 2 (browser, then plain)", len(seen))
	}
	if seen[0].Get("Sec-Fetch-Mode") == "" || strings.Contains(seen[0].Get("User-Agent"), "forager") {
		t.Fatalf("first request should be browser-shaped: %v", seen[0])
	}
	if seen[1].Get("Sec-Fetch-Mode") != "" || !strings.HasPrefix(seen[1].Get("User-Agent"), "forager/") {
		t.Fatalf("retry should be plain and identify itself: %v", seen[1])
	}
}

func TestHTTP_NonForbiddenBlockSkipsPlainRetry(t *testing.T) {
	origin := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/wayback/") {
			_, _ = w.Write([]byte("archived"))
			return
		}
		origin++
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	f := NewHTTP(true, true)
	f.WaybackBase = srv.URL + "/wayback/"
	res, err := f.Fetch(context.Background(), srv.URL+"/down", 1<<20)
	if err != nil || res.Via != "wayback" {
		t.Fatalf("res %+v err %v", res, err)
	}
	if origin != 1 {
		t.Fatalf("origin requests = %d, want 1 (only 403 earns a plain retry)", origin)
	}
}

func TestDefaultWaybackBaseServesRawSnapshot(t *testing.T) {
	// "web/2*/" is the calendar listing page, not an archived copy;
	// "web/2id_/" redirects to the newest snapshot's original bytes.
	if DefaultWaybackBase != "https://web.archive.org/web/2id_/" {
		t.Fatalf("DefaultWaybackBase = %q", DefaultWaybackBase)
	}
}
