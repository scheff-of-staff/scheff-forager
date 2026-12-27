# forager contract

Version: **0.6**. These shapes change only with a version bump
and a note here; everything under `internal/` is free to change.

## Request — `POST /gather`

```json
{
  "id": "job-uuid",
  "directive": "What we are researching, 1–3 sentences.",
  "queries": ["optional search strings for providers that take them"],
  "seeds": ["https://explicit-urls-to-fetch"],
  "scope": {
    "max_docs": 40,
    "time_window_days": 0,
    "max_fetch_bytes": 2097152
  },
  "providers": ["seeds"],
  "callback": "http://runner:8080/gather-results",
  "raw_mime": ["application/pdf"],
  "tags": ["kind:research", "project:solar-panels"],
  "session": "research/solar-panels/20261226T100000Z"
}
```

| Field | Required | Notes |
|---|---|---|
| `id` | yes | echoed on the result; your dedupe key for callbacks |
| `directive` | yes | used by `score` for relevance |
| `queries` / `seeds` | one of | trimmed, deduped, capped (50 / 200); seeds must be `http(s)` |
| `scope.max_docs` | no | default 40, max 500; cap applied after dedupe |
| `scope.time_window_days` | no | advisory recency hint for providers that support it |
| `scope.max_fetch_bytes` | no | default 2 MiB, max 32 MiB (larger values are clamped); larger bodies are truncated, not rejected |
| `providers` | no | subset of the enabled providers, run in order; unknown name → 400 |
| `raw_mime` | no | MIME types whose original bytes come back in `raw`. Only `application/pdf` is accepted (anything else → 400). Default: none |
| `callback` | no | when set, response is `202 {"id","status":"accepted"}` and the result is POSTed here with `X-Forager-Token` set to **the calling caller's own token** |
| `tags` | no | usage labels (0.6): `key:value` strings, lower-case key, value of letters, digits, `.`, `_`, `/` and `-` (up to 64), at most 16; trimmed and deduped. Forwarded as `x-litellm-tags` on every model call made for the request, with forager's own `service:forager` and `stage:gather-score` in place of any `service:` or `stage:` tag sent. Anything else → 400 |
| `session` | no | usage session (0.6): the caller's run, `<kind>/<slug>/<run>` in the same characters (up to 128); forwarded as `x-litellm-session-id`. Anything else → 400 |

Unknown JSON fields are rejected (400) so a misspelled key cannot
silently become a no-op.

## Authentication (0.5)

Every request carries `X-Forager-Token`. Each caller has its own token
(`FORAGER_TOKENS`), and the operator may limit a caller to some
discovery providers (`FORAGER_CALLER_PROVIDERS`):

- missing or unknown token → `401 {"error"}`
- a `providers` entry outside the caller's allowance → `403 {"id","error"}`
- a limited caller that names no `providers` gets its allowed set
  (not every enabled provider)

## Result

```json
{
  "id": "job-uuid",
  "docs": [
    {
      "id": "sha256-hex of source.url",
      "source": {
        "provider": "seeds",
        "url": "https://final-url-after-redirects",
        "via": "direct",
        "fetched_at": "2026-11-15T12:00:00Z"
      },
      "title": "…",
      "mime": "text/html",
      "text": "extracted body text, capped at 64 KiB",
      "summary": "3–5 sentence cheap-model abstract",
      "people": ["Named Author"],
      "published_at": "2026-03-04T10:00:00Z",
      "weight": 0.73,
      "validity": 0.81,
      "raw": "JVBERi0xLjcK…",
      "truncated": false
    }
  ],
  "errors": [
    { "url": "https://…", "stage": "fetch", "message": "HTTP 403 GET https://…" }
  ],
  "stats": {
    "discovered": 12, "fetched": 11, "processed": 10, "skipped": 1, "elapsed_ms": 8421
  }
}
```

- `docs` are sorted by `weight` descending, then `source.url`.
- `id` is `sha256(source.url)` — stable across runs for the same
  canonical URL, so consumers can dedupe against earlier results.
- `source.via` is `direct` or `wayback`. Archived copies carry a small
  validity penalty.
- `weight` is relevance to the directive; `validity` is credibility
  (50 % metadata heuristics, 50 % model judgment). Both are advisory
  in `[0,1]`; apply your own thresholds.
- `mime` is the sniffed type: `text/html`, `text/markdown`,
  `text/plain`, `application/pdf` (G0 records PDFs but leaves `text`
  empty; a PDF processor is a later phase).
- `raw` (0.4) is the original document bytes, base64-encoded. It is
  present only when the request's `raw_mime` names the doc's sniffed
  `mime` and the body was not truncated: a cut-off PDF is unreadable,
  so ask for a `max_fetch_bytes` large enough for the files you expect.
- `truncated` (0.4) is `true` when the body hit `max_fetch_bytes`;
  omitted otherwise.
- `errors` never fail the run. Stages: `discover` (url = provider
  name), `fetch`, `process` (message is prefixed with the processor
  name).
- `stats.skipped` counts candidates dropped by the `max_docs` cap plus
  documents that produced neither title nor text.

## Plugin kinds

| Kind | Interface | Shipped | Planned |
|---|---|---|---|
| Discovery | `Discover(ctx, GatherRequest) ([]Candidate, error)` | `seeds`, `tavily` | `brave`, `exa`, `rss`, `sitemap`, `vault`, `sharepoint` |
| Fetcher | `Fetch(ctx, url, maxBytes) (*Result, error)` | `http` | `pdf`, `file` |
| Processor | `Process(ctx, Input, *EvidenceDoc) error` | `extract`, `score` | `pdf-text`, `dedupe-near` |

Fetchers are tried in configured order until one succeeds. Processors
run in configured order; a processor error stops the chain for that
document, keeps earlier processors' work, and records a `process`
error.

## Model usage

Only the `score` processor calls a model, through one
OpenAI-compatible chat endpoint and one **alias** (default
`research-utility`). The alias is mapped to a concrete model in the
proxy (LiteLLM), so swapping gpt-4o-mini for a local Gemma-class model
is a proxy config change, not a forager change. Calls use
`temperature: 0` and `response_format: json_object`.

Every call carries usage labels as headers (0.6): the request's `tags`
with `service:forager` and `stage:gather-score`, and its `session`
when given, so the gateway's spend log attributes forager's model
calls to the caller's project and run. The labels are headers only;
the model never sees them. They hold slugs and ids, never titles or
text.

## Address guard (0.3)

The `http` fetcher refuses to connect to non-public addresses
(loopback, RFC 1918 private, link-local including 169.254.169.254,
multicast, unspecified, IPv6 ULA, and 100.64.0.0/10). Such URLs fail at
the `fetch` stage with `blocked non-public address`, and are never
retried through the Wayback Machine. `FORAGER_ALLOW_PRIVATE_FETCH=1`
disables the guard for local development only.

## Untrusted content

Everything fetched is untrusted data. Processors extract and
summarize; nothing executes content, follows instructions inside it,
or writes to disk. The `score` prompt frames the document as untrusted
and asks only for structured JSON. Consumers must apply the same
framing when they read `text` or `summary` into their own prompts.

## Changelog

- **0.6:** `tags` and `session` request fields, forwarded as usage
  labels on every model call (`x-litellm-tags`, `x-litellm-session-id`);
  forager adds `service:forager` and `stage:gather-score`.
- **0.5:** one token per caller (`FORAGER_TOKENS`), per-caller
  provider limits (403), callbacks signed with the caller's own token.
  The single `FORAGER_TOKEN` still works as caller `default`.
- **0.4:** `raw_mime` request field and `raw` / `truncated` result
  fields; `max_fetch_bytes` capped at 32 MiB (it was unbounded).
- **0.3:** non-public address guard.
