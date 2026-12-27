package llm

import "context"

// Labels tie a model call to what it was for, so the gateway's spend log
// can be read per project and per run (Scheff contracts, "Usage labels").
// Tags are `key:value` strings; Session names the run. They ride the
// context into CompleteJSON and leave as the gateway's headers
// `x-litellm-tags` and `x-litellm-session-id`. Nothing in them reaches
// the model: they are headers, never part of the request body.
type Labels struct {
	Tags    []string
	Session string
}

type labelsKey struct{}

// WithLabels returns ctx carrying l. A later WithLabels replaces the
// labels wholesale.
func WithLabels(ctx context.Context, l Labels) context.Context {
	return context.WithValue(ctx, labelsKey{}, l)
}

// LabelsFrom returns the labels ctx carries, or none.
func LabelsFrom(ctx context.Context) Labels {
	l, _ := ctx.Value(labelsKey{}).(Labels)
	return l
}
