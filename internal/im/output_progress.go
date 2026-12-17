package im

import "context"

// OutputProgress is an incremental report of verified files, never their
// names, contents or locations. A transport acknowledgement is not a read receipt.
type OutputProgress struct {
	Saved, Sent, Failed, Uncertain int
	SaveFailed                     bool
	// Staged is the subset of Saved intentionally not offered to the transport.
	Staged int `json:",omitempty"`
}

func reportOutput(ctx context.Context, change OutputProgress) {
	if p, ok := ctx.Value(processingProgressContextKey{}).(interface{ ReportOutput(OutputProgress) }); ok {
		p.ReportOutput(change)
	}
}

func savedProgress(n int, saveOnly, failed bool) OutputProgress {
	delta := OutputProgress{Saved: n, SaveFailed: failed}
	if saveOnly {
		delta.Staged = n
	}
	return delta
}
