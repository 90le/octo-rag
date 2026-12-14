package im

import "context"

// OutputProgress is an incremental report of verified files, never their
// names, contents or locations. A transport acknowledgement is not a read receipt.
type OutputProgress struct {
	Saved, Sent, Failed, Uncertain int
	SaveFailed                     bool
}

func reportOutput(ctx context.Context, change OutputProgress) {
	if p, ok := ctx.Value(processingProgressContextKey{}).(interface{ ReportOutput(OutputProgress) }); ok {
		p.ReportOutput(change)
	}
}
