// forager — pluggable source gathering for research pipelines.
//
//	POST /gather   GatherRequest in → GatherResult out (or 202 + callback)
//	GET  /healthz  liveness + enabled plugin names
//
// Configuration is environment-only (see config.example.env). There
// is no config file to drift from the container's env, and no
// secrets ever touch disk inside the image.
//
// Logging is JSON on stdout and carries metadata only: job ids,
// counts, durations, stages, status codes. Document content, prompts,
// and model output are never logged.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/scheff-of-staff/scheff-forager/internal/auth"
	"github.com/scheff-of-staff/scheff-forager/internal/contract"
	"github.com/scheff-of-staff/scheff-forager/internal/llm"
	"github.com/scheff-of-staff/scheff-forager/internal/pipeline"
	"github.com/scheff-of-staff/scheff-forager/internal/registry"
)

// version is set at build time: -ldflags "-X main.version=…" (Makefile
// VERSION, passed through the Dockerfile). A plain go build says "dev".
var version = "dev"

type config struct {
	Listen          string
	Tokens          string // FORAGER_TOKENS: name=token,name=token
	Token           string // FORAGER_TOKEN: legacy single token (caller "default")
	CallerProvs     string // FORAGER_CALLER_PROVIDERS: name=prov,prov;name=prov
	AllowNoToken    bool
	LiteLLMURL      string
	LiteLLMKey      string
	Model           string
	Providers       []string
	Fetchers        []string
	Processors      []string
	Wayback         bool
	AllowPrivate    bool
	TavilyKey       string
	TavilyMax       int
	TavilyDepth     string
	Workers         int
	Timeout         time.Duration
	MaxRequestBytes int64
}

func loadConfig() config {
	c := config{
		Listen:          envStr("FORAGER_LISTEN", ":8090"),
		Tokens:          os.Getenv("FORAGER_TOKENS"),
		Token:           os.Getenv("FORAGER_TOKEN"),
		CallerProvs:     os.Getenv("FORAGER_CALLER_PROVIDERS"),
		AllowNoToken:    envBool("FORAGER_ALLOW_NO_TOKEN", false),
		LiteLLMURL:      strings.TrimSpace(os.Getenv("FORAGER_LITELLM_URL")),
		LiteLLMKey:      os.Getenv("FORAGER_LITELLM_KEY"),
		Model:           envStr("FORAGER_MODEL", "research-utility"),
		Providers:       envList("FORAGER_PROVIDERS"),
		Fetchers:        envList("FORAGER_FETCHERS"),
		Processors:      envList("FORAGER_PROCESSORS"),
		Wayback:         envBool("FORAGER_WAYBACK", true),
		AllowPrivate:    envBool("FORAGER_ALLOW_PRIVATE_FETCH", false),
		TavilyKey:       os.Getenv("FORAGER_TAVILY_KEY"),
		TavilyMax:       envInt("FORAGER_TAVILY_MAX_PER_QUERY", 5),
		TavilyDepth:     envStr("FORAGER_TAVILY_DEPTH", "basic"),
		Workers:         envInt("FORAGER_WORKERS", 4),
		Timeout:         envDur("FORAGER_TIMEOUT", 5*time.Minute),
		MaxRequestBytes: int64(envInt("FORAGER_MAX_REQUEST_BYTES", 1<<20)),
	}
	// Default processor chain depends on whether a model is reachable:
	// extract-only without LiteLLM, extract+score with it. An explicit
	// FORAGER_PROCESSORS always wins (and "score" without a URL is a
	// startup error from the registry — loud, not silent).
	if len(c.Processors) == 0 {
		if c.LiteLLMURL == "" {
			c.Processors = []string{"extract"}
		} else {
			c.Processors = []string{"extract", "score"}
		}
	}
	return c
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)
	cfg := loadConfig()

	callers, err := auth.Parse(cfg.Tokens, cfg.Token, cfg.CallerProvs, cfg.AllowNoToken)
	if err != nil {
		logger.Error("auth configuration invalid (set FORAGER_TOKENS, or FORAGER_ALLOW_NO_TOKEN=1 for local dev only)", "err", err.Error())
		os.Exit(2)
	}
	if cfg.Token != "" {
		logger.Warn("FORAGER_TOKEN (single shared token) is deprecated; use FORAGER_TOKENS=name=token,…")
	}

	var client llm.Client
	if cfg.LiteLLMURL != "" {
		client = llm.NewLiteLLM(cfg.LiteLLMURL, cfg.LiteLLMKey, cfg.Model)
	}
	set, err := registry.Build(registry.Config{
		Providers:         cfg.Providers,
		Fetchers:          cfg.Fetchers,
		Processors:        cfg.Processors,
		WaybackEnabled:    cfg.Wayback,
		AllowPrivateFetch: cfg.AllowPrivate,
		TavilyKey:         cfg.TavilyKey,
		TavilyMaxPerQuery: cfg.TavilyMax,
		TavilyDepth:       cfg.TavilyDepth,
		LLM:               client,
	})
	if err != nil {
		logger.Error("plugin configuration invalid", "err", err.Error())
		os.Exit(2)
	}
	pl := pipeline.New(set, pipeline.Options{Workers: cfg.Workers, Logger: logger})

	names := func() (p, f, pr []string) {
		for _, x := range set.Providers {
			p = append(p, x.Name())
		}
		for _, x := range set.Fetchers {
			f = append(f, x.Name())
		}
		for _, x := range set.Processors {
			pr = append(pr, x.Name())
		}
		return
	}
	provNames, fetchNames, procNames := names()
	if err := callers.CheckProviders(provNames); err != nil {
		logger.Error("auth configuration invalid", "err", err.Error())
		os.Exit(2)
	}

	srv := &server{cfg: cfg, callers: callers, pl: pl, logger: logger, provNames: provNames, fetchNames: fetchNames, procNames: procNames}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", srv.healthz)
	mux.HandleFunc("POST /gather", srv.gather)

	hs := &http.Server{
		Addr:              cfg.Listen,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		// WriteTimeout must exceed the synchronous gather timeout.
		WriteTimeout: cfg.Timeout + 30*time.Second,
		IdleTimeout:  60 * time.Second,
	}

	go func() {
		logger.Info("forager.listen", "addr", cfg.Listen, "version", version, "callers", callers.Names(),
			"providers", provNames, "fetchers", fetchNames, "processors", procNames,
			"wayback", cfg.Wayback, "allow_private_fetch", cfg.AllowPrivate, "workers", cfg.Workers, "model", cfg.Model, "llm", cfg.LiteLLMURL != "")
		if err := hs.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("forager.serve", "err", err.Error())
			os.Exit(1)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = hs.Shutdown(ctx)
	logger.Info("forager.stopped")
}

type server struct {
	cfg        config
	callers    *auth.Callers
	pl         *pipeline.Pipeline
	logger     *slog.Logger
	provNames  []string
	fetchNames []string
	procNames  []string
}

func (s *server) healthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"version":    version,
		"providers":  s.provNames,
		"fetchers":   s.fetchNames,
		"processors": s.procNames,
	})
}

func (s *server) gather(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.callers.Authenticate(r.Header.Get("X-Forager-Token"))
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "missing or invalid X-Forager-Token"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, s.cfg.MaxRequestBytes)
	var req contract.GatherRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request body: " + err.Error()})
		return
	}
	if err := req.Validate(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	providers, err := caller.Allow(req.Providers, s.provNames)
	if err != nil {
		var fe *auth.ForbiddenError
		status := http.StatusBadRequest
		if errors.As(err, &fe) {
			status = http.StatusForbidden
		}
		s.logger.Warn("forager.denied", "job", req.ID, "caller", caller.Name, "err", err.Error())
		writeJSON(w, status, map[string]string{"id": req.ID, "error": err.Error()})
		return
	}
	req.Providers = providers

	if req.Callback != "" {
		s.logger.Info("forager.accept", "job", req.ID, "caller", caller.Name, "mode", "callback", "seeds", len(req.Seeds), "queries", len(req.Queries))
		go s.runAndCallback(req, caller.Token)
		writeJSON(w, http.StatusAccepted, map[string]string{"id": req.ID, "status": "accepted"})
		return
	}

	s.logger.Info("forager.accept", "job", req.ID, "caller", caller.Name, "mode", "sync", "seeds", len(req.Seeds), "queries", len(req.Queries))
	ctx, cancel := context.WithTimeout(r.Context(), s.cfg.Timeout)
	defer cancel()
	res, err := s.pl.Run(ctx, req)
	if err != nil {
		s.logger.Warn("forager.run_failed", "job", req.ID, "err", err.Error())
		status := http.StatusInternalServerError
		if strings.Contains(err.Error(), "not enabled") || strings.Contains(err.Error(), "invalid request") {
			status = http.StatusBadRequest
		}
		writeJSON(w, status, map[string]string{"id": req.ID, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// runAndCallback executes detached from the request and POSTs the
// result to req.Callback signed with the requesting caller's own
// token, so the receiver verifies it with the secret it already holds.
func (s *server) runAndCallback(req contract.GatherRequest, token string) {
	ctx, cancel := context.WithTimeout(context.Background(), s.cfg.Timeout)
	defer cancel()
	res, err := s.pl.Run(ctx, req)
	var payload any = res
	if err != nil {
		s.logger.Warn("forager.run_failed", "job", req.ID, "err", err.Error())
		payload = map[string]string{"id": req.ID, "error": err.Error()}
	}
	body, _ := json.Marshal(payload)
	cctx, ccancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer ccancel()
	creq, err := http.NewRequestWithContext(cctx, http.MethodPost, req.Callback, bytes.NewReader(body))
	if err != nil {
		s.logger.Error("forager.callback_build", "job", req.ID, "err", err.Error())
		return
	}
	creq.Header.Set("Content-Type", "application/json")
	if token != "" {
		creq.Header.Set("X-Forager-Token", token)
	}
	resp, err := http.DefaultClient.Do(creq)
	if err != nil {
		s.logger.Error("forager.callback", "job", req.ID, "err", err.Error())
		return
	}
	_ = resp.Body.Close()
	s.logger.Info("forager.callback", "job", req.ID, "status", resp.StatusCode)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// ── env helpers ───────────────────────────────────────────────────

func envStr(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

func envInt(k string, def int) int {
	v := strings.TrimSpace(os.Getenv(k))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: %s=%q is not an integer; using %d\n", k, v, def)
		return def
	}
	return n
}

func envBool(k string, def bool) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(k)))
	switch v {
	case "":
		return def
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	}
	fmt.Fprintf(os.Stderr, "warning: %s=%q is not a boolean; using %v\n", k, v, def)
	return def
}

func envDur(k string, def time.Duration) time.Duration {
	v := strings.TrimSpace(os.Getenv(k))
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: %s=%q is not a duration; using %s\n", k, v, def)
		return def
	}
	return d
}

func envList(k string) []string {
	v := strings.TrimSpace(os.Getenv(k))
	if v == "" {
		return nil
	}
	parts := strings.Split(v, ",")
	out := parts[:0]
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
