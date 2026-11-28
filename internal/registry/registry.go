// Package registry is the compiled-in plugin catalogue.
//
// Go's runtime plugin loader is brittle across builds and platforms,
// so forager links every plugin into the binary and enables them by
// name from config. Adding a plugin is: implement the interface,
// register a constructor here, document it in docs/contract.md.
package registry

import (
	"fmt"
	"sort"
	"strings"

	"github.com/scheff-of-staff/scheff-forager/internal/discovery"
	"github.com/scheff-of-staff/scheff-forager/internal/fetch"
	"github.com/scheff-of-staff/scheff-forager/internal/llm"
	"github.com/scheff-of-staff/scheff-forager/internal/process"
)

// Config is what the registry needs to construct plugins. Values come
// from the environment in cmd/forager; tests build it directly.
type Config struct {
	// Providers lists enabled discovery plugins by name. Empty means
	// just "seeds".
	Providers []string
	// Fetchers lists enabled fetchers in preference order. Empty means
	// just "http".
	Fetchers []string
	// Processors lists the processor chain in run order. Empty means
	// "extract,score". "score" requires LLM to be non-nil.
	Processors []string
	// TavilyKey enables the "tavily" provider; required if it is listed.
	TavilyKey string
	// TavilyMaxPerQuery / TavilyDepth tune the tavily provider.
	TavilyMaxPerQuery int
	TavilyDepth       string
	// WaybackEnabled toggles the archive fallback in the http fetcher.
	WaybackEnabled bool
	// AllowPrivateFetch disables the non-public-address guard. Local
	// development and tests only — never in a deployment.
	AllowPrivateFetch bool
	// LLM is the chat client for processors that need one; nil
	// disables them (an enabled "score" with nil LLM is a config
	// error, not a silent no-op).
	LLM llm.Client
}

// Set is the resolved plugin set a pipeline runs with.
type Set struct {
	Providers  []discovery.Provider
	Fetchers   []fetch.Fetcher
	Processors []process.Processor
}

var providerCtors = map[string]func(Config) (discovery.Provider, error){
	"seeds": func(Config) (discovery.Provider, error) { return discovery.NewSeeds(), nil },
	"tavily": func(c Config) (discovery.Provider, error) {
		if c.TavilyKey == "" {
			return nil, fmt.Errorf("provider %q needs FORAGER_TAVILY_KEY", "tavily")
		}
		return discovery.NewTavily(c.TavilyKey, c.TavilyMaxPerQuery, c.TavilyDepth), nil
	},
}

var fetcherCtors = map[string]func(Config) (fetch.Fetcher, error){
	"http": func(c Config) (fetch.Fetcher, error) {
		return fetch.NewHTTP(c.WaybackEnabled, c.AllowPrivateFetch), nil
	},
}

var processorCtors = map[string]func(Config) (process.Processor, error){
	"extract": func(Config) (process.Processor, error) { return process.NewExtract(), nil },
	"score": func(c Config) (process.Processor, error) {
		if c.LLM == nil {
			return nil, fmt.Errorf("processor %q needs an LLM client; set FORAGER_LITELLM_URL or remove it from FORAGER_PROCESSORS", "score")
		}
		return process.NewScore(c.LLM), nil
	},
}

// Names returns the known plugin names per kind, sorted, for --help
// and error messages.
func Names() (providers, fetchers, processors []string) {
	for k := range providerCtors {
		providers = append(providers, k)
	}
	for k := range fetcherCtors {
		fetchers = append(fetchers, k)
	}
	for k := range processorCtors {
		processors = append(processors, k)
	}
	sort.Strings(providers)
	sort.Strings(fetchers)
	sort.Strings(processors)
	return
}

// Build resolves names to constructed plugins. Unknown names are an
// error — a typo in config should fail at startup, not silently drop
// a source.
func Build(c Config) (*Set, error) {
	providers := c.Providers
	if len(providers) == 0 {
		providers = []string{"seeds"}
	}
	fetchers := c.Fetchers
	if len(fetchers) == 0 {
		fetchers = []string{"http"}
	}
	processors := c.Processors
	if len(processors) == 0 {
		processors = []string{"extract", "score"}
	}

	s := &Set{}
	for _, n := range providers {
		n = strings.ToLower(strings.TrimSpace(n))
		ctor, ok := providerCtors[n]
		if !ok {
			return nil, fmt.Errorf("unknown discovery provider %q", n)
		}
		p, err := ctor(c)
		if err != nil {
			return nil, err
		}
		s.Providers = append(s.Providers, p)
	}
	for _, n := range fetchers {
		n = strings.ToLower(strings.TrimSpace(n))
		ctor, ok := fetcherCtors[n]
		if !ok {
			return nil, fmt.Errorf("unknown fetcher %q", n)
		}
		f, err := ctor(c)
		if err != nil {
			return nil, err
		}
		s.Fetchers = append(s.Fetchers, f)
	}
	for _, n := range processors {
		n = strings.ToLower(strings.TrimSpace(n))
		ctor, ok := processorCtors[n]
		if !ok {
			return nil, fmt.Errorf("unknown processor %q", n)
		}
		p, err := ctor(c)
		if err != nil {
			return nil, err
		}
		s.Processors = append(s.Processors, p)
	}
	return s, nil
}

// Subset returns the providers from s whose names are in want (in
// want's order), or all of s.Providers when want is empty. Unknown
// names error so a per-request typo surfaces instead of silently
// narrowing the run.
func (s *Set) Subset(want []string) ([]discovery.Provider, error) {
	if len(want) == 0 {
		return s.Providers, nil
	}
	byName := make(map[string]discovery.Provider, len(s.Providers))
	for _, p := range s.Providers {
		byName[p.Name()] = p
	}
	out := make([]discovery.Provider, 0, len(want))
	for _, n := range want {
		p, ok := byName[strings.ToLower(strings.TrimSpace(n))]
		if !ok {
			return nil, fmt.Errorf("provider %q is not enabled on this forager", n)
		}
		out = append(out, p)
	}
	return out, nil
}
