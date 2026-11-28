package fetch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// DefaultWaybackBase is the Wayback Machine's raw-snapshot endpoint.
// Appending the original URL and following the 3xx lands on the
// newest archived copy's original bytes ("id_" strips the archive's
// toolbar and rewriting, which matters for PDFs). Note "web/2*/" is
// the calendar listing page, not a snapshot.
const DefaultWaybackBase = "https://web.archive.org/web/2id_/"

// plainUserAgent identifies forager honestly. It is used for one retry
// when the browser-shaped request is refused with 403: some bot
// managers reject a Chrome User-Agent whose TLS handshake is plainly
// not Chrome's, yet serve a client that doesn't pretend.
const plainUserAgent = "forager/1 (+https://github.com/scheff-of-staff/scheff-forager)"

// defaultUserAgent presents as a current desktop Chrome. Many
// Cloudflare-fronted sites 403 anything that self-identifies as a
// bot; this plus the matching Accept-* / Sec-Fetch-* headers clears
// the default managed rules. It does not defeat JS challenges
// (Turnstile) — that is what the Wayback fallback is for.
const defaultUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/122.0.0.0 Safari/537.36"

// HTTP is the default fetcher: a browser-shaped GET with bounded
// redirects and body size, and an optional retry through the Wayback
// Machine when the origin blocks or fails.
type HTTP struct {
	Client         *http.Client
	WaybackEnabled bool
	WaybackBase    string
	UserAgent      string
}

// ErrBlockedAddress is returned when a URL resolves to a non-public
// address. Forager runs inside private networks (a compose network, a
// tailnet) next to services that trust their neighbours; seeds and
// search results are untrusted, so without this check a seed such as
// http://litellm:4000/ or http://169.254.169.254/ would be fetched from
// inside the network and its response copied into a report (SSRF).
var ErrBlockedAddress = errors.New("blocked non-public address")

// publicOnly is a net.Dialer Control hook: it runs on the resolved IP
// for every connection, including each redirect hop, so neither DNS
// rebinding nor a redirect to an internal host can bypass it.
func publicOnly(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return fmt.Errorf("%w: unparseable %q", ErrBlockedAddress, host)
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() || ip.IsUnspecified() || ip.IsInterfaceLocalMulticast() || isCGNAT(ip) {
		return fmt.Errorf("%w: %s", ErrBlockedAddress, ip)
	}
	return nil
}

// isCGNAT covers 100.64.0.0/10 — carrier-grade NAT, which is also the
// range Tailscale assigns to tailnet devices.
func isCGNAT(ip net.IP) bool {
	v4 := ip.To4()
	return v4 != nil && v4[0] == 100 && v4[1]&0xC0 == 64
}

// NewHTTP returns a fetcher with a 60s per-request client that follows
// at most 5 redirects. Connections to non-public addresses are refused
// unless allowPrivate is set (local development and tests only).
func NewHTTP(wayback, allowPrivate bool) *HTTP {
	dialer := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
	if !allowPrivate {
		dialer.Control = publicOnly
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = dialer.DialContext
	transport.Proxy = nil // a proxy would dial on our behalf and bypass the check
	return &HTTP{
		Client: &http.Client{
			Transport: transport,
			Timeout:   60 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 5 {
					return errors.New("stopped after 5 redirects")
				}
				return nil
			},
		},
		WaybackEnabled: wayback,
		WaybackBase:    DefaultWaybackBase,
		UserAgent:      defaultUserAgent,
	}
}

// Name implements Fetcher.
func (*HTTP) Name() string { return "http" }

// StatusError is returned for non-2xx final responses so callers can
// branch on the code.
type StatusError struct {
	Code int
	URL  string
}

func (e *StatusError) Error() string { return fmt.Sprintf("HTTP %d GET %s", e.Code, e.URL) }

// blockStatuses are the codes we treat as "the origin refused or is
// unwell — an archive copy may still exist". 401/404 are deliberately
// absent: an auth wall or a true missing page is not something the
// Wayback Machine can fix, so retrying there just wastes a call.
var blockStatuses = map[int]bool{403: true, 429: true, 451: true, 500: true, 502: true, 503: true, 504: true}

// BlockedShape reports whether err looks like a block / outage worth
// retrying via the archive: a listed status, or a transport error
// (DNS, connection refused, timeout).
func BlockedShape(err error) bool {
	if err == nil {
		return false
	}
	var se *StatusError
	if errors.As(err, &se) {
		return blockStatuses[se.Code]
	}
	var ne net.Error
	if errors.As(err, &ne) {
		return true
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		return true
	}
	s := err.Error()
	return strings.Contains(s, "connection refused") || strings.Contains(s, "no such host") || strings.Contains(s, "timeout")
}

// Fetch implements Fetcher: direct GET first; on a block-shaped
// failure, one retry through the Wayback Machine.
func (h *HTTP) Fetch(ctx context.Context, target string, maxBytes int64) (*Result, error) {
	res, err := h.get(ctx, target, maxBytes, false)
	var se *StatusError
	if err != nil && errors.As(err, &se) && se.Code == http.StatusForbidden {
		res, err = h.get(ctx, target, maxBytes, true)
	}
	if err == nil {
		res.URL = target
		res.Via = "direct"
		return res, nil
	}
	if !h.WaybackEnabled || !BlockedShape(err) || errors.Is(err, ErrBlockedAddress) {
		return nil, err
	}
	base := h.WaybackBase
	if base == "" {
		base = DefaultWaybackBase
	}
	wb, err2 := h.get(ctx, base+target, maxBytes, false)
	if err2 != nil {
		return nil, fmt.Errorf("direct: %v; wayback: %w", err, err2)
	}
	wb.URL = target
	wb.Via = "wayback"
	return wb, nil
}

func (h *HTTP) get(ctx context.Context, target string, maxBytes int64, plain bool) (*Result, error) {
	if maxBytes <= 0 {
		maxBytes = 2 * 1024 * 1024
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, fmt.Errorf("request: %w", err)
	}
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,application/pdf,text/plain;q=0.8,*/*;q=0.7")
	req.Header.Set("Accept-Encoding", "identity")
	if plain {
		req.Header.Set("User-Agent", plainUserAgent)
	} else {
		ua := h.UserAgent
		if ua == "" {
			ua = defaultUserAgent
		}
		req.Header.Set("User-Agent", ua)
		req.Header.Set("Accept-Language", "en-US,en;q=0.9")
		req.Header.Set("Cache-Control", "no-cache")
		req.Header.Set("Pragma", "no-cache")
		req.Header.Set("DNT", "1")
		req.Header.Set("Upgrade-Insecure-Requests", "1")
		req.Header.Set("Sec-Fetch-Dest", "document")
		req.Header.Set("Sec-Fetch-Mode", "navigate")
		req.Header.Set("Sec-Fetch-Site", "none")
		req.Header.Set("Sec-Fetch-User", "?1")
	}

	client := h.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	finalURL := target
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
		return nil, &StatusError{Code: resp.StatusCode, URL: finalURL}
	}

	// Read one byte past the cap so we can flag truncation without
	// buffering an unbounded body.
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read body: %w", err)
	}
	truncated := false
	if int64(len(body)) > maxBytes {
		body = body[:maxBytes]
		truncated = true
	}

	mt := ""
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		if parsed, _, err := mime.ParseMediaType(ct); err == nil {
			mt = strings.ToLower(parsed)
		}
	}
	return &Result{
		FinalURL:  finalURL,
		Status:    resp.StatusCode,
		MIME:      mt,
		Body:      body,
		Truncated: truncated,
	}, nil
}
