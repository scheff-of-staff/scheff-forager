// Package process defines the Processor plugin interface: turn a
// fetched body into (and enrich) an EvidenceDoc.
//
// Processors run in a configured order over each document. The
// shipped set is:
//
//	extract — bytes → Title, Text, People, PublishedAt, MIME sniff
//	score   — Text + directive → Summary, Weight, Validity (cheap model)
//
// Every processor treats document content as UNTRUSTED. Nothing in a
// processor executes, follows links, or obeys instructions found in
// the body; the only side effect is mutating the EvidenceDoc.
package process

import (
	"context"

	"github.com/scheff-of-staff/scheff-forager/internal/contract"
	"github.com/scheff-of-staff/scheff-forager/internal/fetch"
)

// Input bundles what a processor may read.
type Input struct {
	// Directive is the research statement, for relevance scoring.
	Directive string
	// Hint is the discovery provider's optional snippet. UNTRUSTED.
	Hint string
	// Raw is the fetch result. Processors must not retain Raw.Body
	// beyond the call; the pipeline releases it after the chain.
	Raw *fetch.Result
}

// Processor is the processing plugin interface.
type Processor interface {
	// Name is the stable config identifier ("extract", "score").
	Name() string
	// Process enriches doc in place. An error marks the document as
	// failed at this stage; earlier processors' work on doc is kept
	// and the pipeline records the error.
	Process(ctx context.Context, in Input, doc *contract.EvidenceDoc) error
}
