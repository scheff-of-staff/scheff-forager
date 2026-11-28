// Package auth identifies forager's callers and limits what each may do.
//
// Every caller has its own token (FORAGER_TOKENS="runner=…,writer=…"),
// so one can be rotated or revoked without touching the others, logs
// say who asked, and callbacks are signed with the requesting caller's
// own token. A caller can also be held to a subset of discovery
// providers (FORAGER_CALLER_PROVIDERS="writer=seeds"), so a leaked
// token can't spend a paid search API.
//
// The legacy single FORAGER_TOKEN is still accepted as the caller
// "default" (unrestricted) while deployments move to named tokens.
package auth

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// MinTokenLen applies to named tokens. The legacy token is exempt so
// an existing deployment keeps starting.
const MinTokenLen = 16

var nameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// reserved names are used internally.
var reserved = map[string]bool{"default": true, "anonymous": true}

// Caller is one authenticated client.
type Caller struct {
	Name  string
	Token string // sent back on callbacks; "" for anonymous
	// Providers, when non-nil, is the only set of discovery providers
	// this caller may use. Nil means unrestricted.
	Providers []string
}

// Callers is the configured set.
type Callers struct {
	list      []Caller
	anonymous bool
}

// ForbiddenError is returned when a caller asks for a provider outside
// its allowance.
type ForbiddenError struct {
	Caller, Provider string
}

func (e *ForbiddenError) Error() string {
	return fmt.Sprintf("caller %q may not use provider %q", e.Caller, e.Provider)
}

// Parse builds the caller set from FORAGER_TOKENS, FORAGER_TOKEN
// (legacy) and FORAGER_CALLER_PROVIDERS. allowNone permits running
// with no tokens at all (local development); it never applies once a
// token is configured. Errors name callers, never tokens.
func Parse(tokens, legacy, limits string, allowNone bool) (*Callers, error) {
	c := &Callers{}
	seenTok := map[string]string{}
	for _, pair := range splitList(tokens, ",") {
		name, tok, ok := strings.Cut(pair, "=")
		name, tok = strings.TrimSpace(name), strings.TrimSpace(tok)
		if !ok || name == "" {
			return nil, errors.New("FORAGER_TOKENS entries must be name=token")
		}
		if !nameRe.MatchString(name) || reserved[name] {
			return nil, fmt.Errorf("FORAGER_TOKENS: invalid caller name %q (lowercase letters, digits, hyphens; not default/anonymous)", name)
		}
		if len(tok) < MinTokenLen {
			return nil, fmt.Errorf("FORAGER_TOKENS: token for %q is shorter than %d characters", name, MinTokenLen)
		}
		if c.find(name) != nil {
			return nil, fmt.Errorf("FORAGER_TOKENS: caller %q is listed twice", name)
		}
		if other, dup := seenTok[tok]; dup {
			return nil, fmt.Errorf("FORAGER_TOKENS: %q and %q share a token", other, name)
		}
		seenTok[tok] = name
		c.list = append(c.list, Caller{Name: name, Token: tok})
	}
	if legacy = strings.TrimSpace(legacy); legacy != "" {
		if other, dup := seenTok[legacy]; dup {
			return nil, fmt.Errorf("FORAGER_TOKEN reuses the token of %q", other)
		}
		c.list = append(c.list, Caller{Name: "default", Token: legacy})
	}
	if len(c.list) == 0 {
		if !allowNone {
			return nil, errors.New("no tokens configured: set FORAGER_TOKENS (or FORAGER_TOKEN)")
		}
		c.anonymous = true
	}

	seenLimit := map[string]bool{}
	for _, entry := range splitList(limits, ";") {
		name, provs, ok := strings.Cut(entry, "=")
		name = strings.TrimSpace(name)
		if !ok || name == "" {
			return nil, errors.New("FORAGER_CALLER_PROVIDERS entries must be name=provider[,provider]")
		}
		caller := c.find(name)
		if caller == nil || name == "default" {
			return nil, fmt.Errorf("FORAGER_CALLER_PROVIDERS: unknown caller %q", name)
		}
		if seenLimit[name] {
			return nil, fmt.Errorf("FORAGER_CALLER_PROVIDERS: caller %q is listed twice", name)
		}
		seenLimit[name] = true
		list := splitList(strings.ToLower(provs), ",")
		if len(list) == 0 {
			return nil, fmt.Errorf("FORAGER_CALLER_PROVIDERS: caller %q has an empty provider list", name)
		}
		caller.Providers = list
	}
	return c, nil
}

// CheckProviders fails if a limit names a provider this forager does
// not run, so a typo is a startup error rather than a silent denial.
func (c *Callers) CheckProviders(enabled []string) error {
	on := toSet(enabled)
	for _, caller := range c.list {
		for _, p := range caller.Providers {
			if !on[p] {
				return fmt.Errorf("FORAGER_CALLER_PROVIDERS: %q allows %q, which is not enabled", caller.Name, p)
			}
		}
	}
	return nil
}

// Names lists the configured callers, sorted, for the startup log.
func (c *Callers) Names() []string {
	out := make([]string, 0, len(c.list))
	for _, caller := range c.list {
		out = append(out, caller.Name)
	}
	sort.Strings(out)
	return out
}

// Authenticate matches the X-Forager-Token header value. Every token
// is compared in constant time, and the loop never exits early, so
// timing reveals neither which token matched nor how many exist.
func (c *Callers) Authenticate(header string) (*Caller, bool) {
	if c.anonymous {
		return &Caller{Name: "anonymous"}, true
	}
	var match *Caller
	for i := range c.list {
		if subtle.ConstantTimeCompare([]byte(header), []byte(c.list[i].Token)) == 1 {
			match = &c.list[i]
		}
	}
	if match == nil || header == "" {
		return nil, false
	}
	return match, true
}

// Allow returns the providers a request may run. An unrestricted
// caller's request passes through unchanged. A restricted caller's
// empty request means "all of mine that are enabled"; naming any
// provider outside its allowance is a *ForbiddenError.
func (caller *Caller) Allow(requested, enabled []string) ([]string, error) {
	if caller.Providers == nil {
		return requested, nil
	}
	allowed := toSet(caller.Providers)
	if len(requested) == 0 {
		on := toSet(enabled)
		var out []string
		for _, p := range caller.Providers {
			if on[p] {
				out = append(out, p)
			}
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("caller %q has no enabled provider", caller.Name)
		}
		return out, nil
	}
	out := make([]string, 0, len(requested))
	for _, p := range requested {
		p = strings.ToLower(strings.TrimSpace(p))
		if !allowed[p] {
			return nil, &ForbiddenError{Caller: caller.Name, Provider: p}
		}
		out = append(out, p)
	}
	return out, nil
}

func (c *Callers) find(name string) *Caller {
	for i := range c.list {
		if c.list[i].Name == name {
			return &c.list[i]
		}
	}
	return nil
}

func splitList(s, sep string) []string {
	var out []string
	for _, p := range strings.Split(s, sep) {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func toSet(list []string) map[string]bool {
	m := make(map[string]bool, len(list))
	for _, v := range list {
		m[strings.ToLower(strings.TrimSpace(v))] = true
	}
	return m
}
