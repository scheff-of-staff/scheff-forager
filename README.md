# forager

Pluggable source gathering for research pipelines. You give it a
**directive** (what you're researching) plus **seed URLs** and/or
**search queries**. It finds candidate pages, fetches them, extracts
the text, scores each one for relevance and credibility, and returns
normalized **evidence documents** for your own pipeline to reason over.

Forager does the cheap, mechanical part of research (finding and
reading). It never decides what a finding *is*; that's the consumer's
job. In Scheff of Staff the consumer is
[scheff-runner](https://github.com/scheff-of-staff/scheff-runner).

```
POST /gather ─▶ discover ─▶ fetch ─▶ extract ─▶ score ─▶ GatherResult
               (seeds,     (http +   (title,    (summary,
                tavily)     wayback)  text,      weight,
                                      people,    validity)
                                      date)
```

**What it does today.** Discovery: `seeds`, `tavily`. Fetch: `http` with a
browser-shaped request (one plain retry when that is refused with 403),
Wayback Machine fallback to the newest snapshot's original bytes, and a
non-public-address
guard. Process: `extract`, `score`. PDFs can come back as raw bytes
(`raw_mime`) for consumers that give the file to a model. Not yet: PDF
text, RSS, sitemap, vault search.

---

## Quick start (local)

You need Go 1.26+.

```
make check
FORAGER_ALLOW_NO_TOKEN=1 FORAGER_ALLOW_PRIVATE_FETCH=1 make run
```

In a second terminal:

```
curl -s localhost:8090/healthz
curl -s localhost:8090/gather -H 'Content-Type: application/json' \
  -d '{"id":"demo","directive":"How does entanglement swapping scale?","seeds":["https://en.wikipedia.org/wiki/Quantum_teleportation"]}' \
  | jq '{errors, stats, doc: (.docs[0] | {title, weight, validity, summary})}'
```

That run is **extract-only**: no model is configured, so `summary` is
empty and `weight`/`validity` come from heuristics. To get real
scoring, point forager at a LiteLLM proxy (see *Scoring with a model*).

`FORAGER_ALLOW_PRIVATE_FETCH=1` is only needed if you test against
local URLs. Never set it in a deployment.

### Scoring with a model

Forager calls one OpenAI-compatible endpoint by model **alias**
(default `research-utility`), so the concrete model is chosen in your
proxy, not here.

In Scheff of Staff, LiteLLM is only reachable inside the compose
network, so from your workstation you tunnel to it. On the server, find the
container IP:

```
docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' $(docker ps -qf name=litellm)
```

Then on your workstation (`<server>` is the server's SSH name):

```
ssh -f -N -L 127.0.0.1:4000:<litellm-ip>:4000 <server>
read -s "LK?LiteLLM key: " && echo
FORAGER_ALLOW_NO_TOKEN=1 FORAGER_LITELLM_URL=http://127.0.0.1:4000 FORAGER_LITELLM_KEY=$LK make run
```

Close the tunnel afterwards with `pkill -f 'ssh -f -N -L 127.0.0.1:4000'`.

### Web search with Tavily

Add `FORAGER_PROVIDERS=seeds,tavily FORAGER_TAVILY_KEY=tvly-…` and
send `queries` in the request:

```
curl -s localhost:8090/gather -H 'Content-Type: application/json' \
  -d '{"id":"demo2","directive":"State of quantum repeaters","queries":["quantum repeater 2025 experiment","entanglement swapping fiber distance record"]}' \
  | jq '.docs[] | {title, url: .source.url, weight}'
```

---

## Deploying (Scheff of Staff)

Forager ships as a container image built on your workstation and loaded
straight into the server's Docker over SSH. No registry, no login.
Tell `make ship` the server's SSH name with `HOST=<server>`, or once in
a gitignored `local.mk` (`HOST = <server>`).

```
make check
make ship VERSION=0.5.1
```

`make ship` builds for `linux/amd64` (set `PLATFORM=linux/arm64` for an
arm64 server), then runs `docker save | gzip | ssh $HOST 'gunzip | docker load'`.
Then in the scheff-of-staff hub, set `scheff_forager_image_tag` in your
`settings.yml` (the deploy rewrites the server's `.env`, so an edit
there doesn't last), `make deploy`, and on the server
`make research-up`.

**Published images.** `ghcr.io/scheff-of-staff/scheff-forager` has amd64 and arm64
builds of each release, so a server can pull instead of `make ship`.
Releases come from GitHub Actions
([`release.yml`](.github/workflows/release.yml)): bump `VERSION` in the
Makefile through a pull request, then push a matching tag
(`git tag vX.Y.Z && git push origin vX.Y.Z`). The workflow runs the
checks, refuses a tag that doesn't match the Makefile, and pushes the
version and `latest` for amd64 and arm64. `make release` still
publishes by hand after `docker login ghcr.io`.

`make release` (multi-arch push to GHCR) exists for anyone publishing
the image, but isn't used for Scheff.

---

## Configuration

Environment only. Template: [config.example.env](config.example.env).

| Variable | Default | Purpose |
|---|---|---|
| `FORAGER_LISTEN` | `:8090` | bind address |
| `FORAGER_TOKENS` | — | one token per caller, `name=token,name=token`, sent as `X-Forager-Token` (16+ chars, all different); required unless `FORAGER_ALLOW_NO_TOKEN=1` |
| `FORAGER_CALLER_PROVIDERS` | — | per-caller provider limits, `name=prov[,prov];name=prov`; e.g. `writer=seeds` keeps that caller off paid search. A disallowed provider is a 403 |
| `FORAGER_TOKEN` | — | deprecated single shared token, accepted as the unrestricted caller `default` |
| `FORAGER_LITELLM_URL` / `_KEY` | — | OpenAI-compatible endpoint for scoring; empty = extract-only |
| `FORAGER_MODEL` | `research-utility` | model **alias** |
| `FORAGER_PROVIDERS` | `seeds` | discovery plugins, comma-separated |
| `FORAGER_TAVILY_KEY` | — | Tavily API key; required when `tavily` is enabled |
| `FORAGER_TAVILY_MAX_PER_QUERY` / `_DEPTH` | `5` / `basic` | results per query; `advanced` costs 2 credits |
| `FORAGER_FETCHERS` | `http` | fetchers in preference order |
| `FORAGER_PROCESSORS` | `extract[,score]` | processor chain; `score` is added automatically when a LiteLLM URL is set |
| `FORAGER_WAYBACK` | `1` | retry blocked/failed fetches through the Wayback Machine |
| `FORAGER_ALLOW_PRIVATE_FETCH` | `0` | **dev only**: allow fetching loopback/private/tailnet addresses |
| `FORAGER_WORKERS` | `4` | fetch+process concurrency |
| `FORAGER_TIMEOUT` | `5m` | per-run ceiling |
| `FORAGER_MAX_REQUEST_BYTES` | `1048576` | request body cap |

A typo in a plugin name, or `tavily`/`score` enabled without its
key/URL, stops forager at startup with a clear error. It doesn't
silently drop a source.

---

## API

`POST /gather`: body is a `GatherRequest`; response is a
`GatherResult` (200). If the request has a `callback` URL, the
response is `202 {"id","status":"accepted"}` and the result is POSTed
to the callback with the same `X-Forager-Token`.

A request may carry `tags` and `session` (contract 0.6): usage labels
that forager forwards as headers on every model call it makes for the
request, adding `service:forager` and `stage:gather-score`, so the
gateway's spend log attributes those calls to the caller's project and
run. Labels are slugs and ids only; the model never sees them.

`GET /healthz`: version and enabled plugins.

Shapes are in [docs/contract.md](docs/contract.md). That contract is
the stable surface; everything under `internal/` may change.

---

## Troubleshooting

| Symptom | Cause / fix |
|---|---|
| `summary` null, `weight` exactly 0.5 | scoring failed. Look in `.errors` for the `process` stage message |
| `score: llm: … connection refused` | LiteLLM unreachable: tunnel down, or wrong URL |
| `score: llm: HTTP 400 … Invalid model name` | the `research-utility` alias isn't defined in LiteLLM (restart LiteLLM after editing its config) |
| `fetch: … blocked non-public address` | the URL resolves to a private/internal address. Intended in deployment; set `FORAGER_ALLOW_PRIVATE_FETCH=1` only for local tests |
| `fetch: direct: HTTP 403 …; wayback: …` | the site blocks bots and has no usable archive copy. Paste the content into your pipeline manually |
| `tavily "…": HTTP 401` | bad or missing `FORAGER_TAVILY_KEY` |
| no docs, `discovered: 0` | no seeds, and either no queries or no search provider enabled |

---

## Plugins

Three kinds, compiled in, enabled by name:

- **Discovery** finds candidate URLs: `seeds`, `tavily` (shipped);
  `brave`, `exa`, `rss`, `sitemap`, `vault`, `sharepoint` (planned).
- **Fetcher** gets bytes: `http` (shipped); `pdf`, `file` (planned).
- **Processor** enriches the document: `extract`, `score` (shipped);
  `pdf-text` (planned).

To add one: implement the interface in `internal/{discovery,fetch,process}`,
register a constructor in `internal/registry`, add tests, and document
it in `docs/contract.md`. Go's runtime plugin loader is deliberately
not used.

## Security

- Everything fetched is **untrusted**. Processors extract and
  summarize; nothing executes content, follows instructions inside it,
  or writes to disk. Forager has no filesystem output at all.
- **No internal fetches.** The `http` fetcher refuses loopback, private,
  link-local, multicast, cloud-metadata and tailnet (100.64.0.0/10)
  addresses. The check runs on the resolved IP for every connection,
  including redirect hops, so DNS rebinding and redirects can't get
  around it. Without it, a seed URL in an email could make forager read
  your own internal services into a report.
- Outbound calls: the requested fetches, the Wayback Machine, Tavily,
  your model endpoint, your callback.
- Logs are metadata only (job ids, counts, durations, statuses).
- The token is compared in constant time. Run forager on a private
  network anyway.

## Layout

```
cmd/forager/        HTTP server, env config
internal/contract/  GatherRequest / EvidenceDoc / GatherResult (stable)
internal/discovery/ Provider interface + seeds + tavily
internal/fetch/     Fetcher interface + http (wayback, address guard)
internal/process/   Processor interface + extract + score
internal/llm/       OpenAI-compatible chat client (alias-only)
internal/registry/  compiled-in plugin catalogue
internal/pipeline/  discover → fetch → process orchestration
docs/contract.md    the public contract
```

## Checks and CI

`make check` runs `go vet` and `go test`. `make pii-scan` checks every
tracked file for personal data: copy `.pii-patterns.example` to the
gitignored `.pii-patterns` and fill in your own names, domains and
addresses (it prints file and line numbers, never the match).

CI (`.github/workflows/ci.yml`) runs on every push to `main` and every
pull request: `go vet`, `go test`, `govulncheck`, gitleaks over the
whole history, and the personal-data scan, whose patterns come from the
`PII_PATTERNS` repository secret (a fork's pull request skips that one
scan with a warning). Actions are pinned to commits and tools to exact
versions.

## License

Apache License 2.0. See [LICENSE](LICENSE) and [NOTICE](NOTICE).
