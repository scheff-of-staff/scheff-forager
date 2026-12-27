package contract

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// MaxTags caps the usage tags on one request.
const MaxTags = 16

// Usage labels (Scheff contracts, "Usage labels") travel to the model
// gateway as HTTP headers, so they are kept to what a header carries
// cleanly: a tag is `key:value` with a lower-case key and a value of
// letters, digits, dots, underscores, slashes and hyphens; a session is
// a path-like string of the same characters.
var (
	tagRe     = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}:[A-Za-z0-9._/-]{1,64}$`)
	sessionRe = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,128}$`)
)

// validateLabels tidies and checks Tags and Session: trimmed, empty
// entries and repeats dropped, each the shape a header can carry.
func (r *GatherRequest) validateLabels() error {
	tags := make([]string, 0, len(r.Tags))
	seen := make(map[string]bool, len(r.Tags))
	for _, t := range r.Tags {
		t = strings.TrimSpace(t)
		if t == "" || seen[t] {
			continue
		}
		if !tagRe.MatchString(t) {
			return fmt.Errorf("tags: %q is not key:value in letters, digits, dots, underscores, slashes and hyphens", t)
		}
		seen[t] = true
		tags = append(tags, t)
	}
	if len(tags) > MaxTags {
		return fmt.Errorf("tags: %d, at most %d", len(tags), MaxTags)
	}
	if len(tags) == 0 {
		tags = nil
	}
	r.Tags = tags
	r.Session = strings.TrimSpace(r.Session)
	if r.Session != "" && !sessionRe.MatchString(r.Session) {
		return errors.New("session: letters, digits, dots, underscores, slashes and hyphens, up to 128")
	}
	return nil
}
