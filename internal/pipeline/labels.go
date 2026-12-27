package pipeline

import (
	"strings"

	"github.com/scheff-of-staff/scheff-forager/internal/contract"
	"github.com/scheff-of-staff/scheff-forager/internal/llm"
)

// Forager's own usage labels: the service that makes the model call and
// the stage of the caller's work it stands for.
const (
	serviceTag = "service:forager"
	stageTag   = "stage:gather-score"
)

// runLabels is what every model call of a run carries: the caller's tags
// with forager's service and stage in place of the caller's own (a
// `service:runner` or `stage:plan` describes the caller's call, not this
// one), and the caller's session.
func runLabels(req contract.GatherRequest) llm.Labels {
	tags := make([]string, 0, len(req.Tags)+2)
	for _, t := range req.Tags {
		if strings.HasPrefix(t, "service:") || strings.HasPrefix(t, "stage:") {
			continue
		}
		tags = append(tags, t)
	}
	return llm.Labels{Tags: append(tags, serviceTag, stageTag), Session: req.Session}
}
