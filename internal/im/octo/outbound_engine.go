package octo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"github.com/google/uuid"
)

type writeBoundaryMode int

const (
	// boundaryNone reuses the caller's context without minting new write boundaries.
	boundaryNone writeBoundaryMode = iota
	// boundaryAfterFirst mints a fresh write boundary for every segment after StartIndex.
	boundaryAfterFirst
	// boundaryAfterFirstOrOverflow mints a fresh write boundary after StartIndex
	// or on StartIndex itself whenever overflow was attempted before text delivery.
	boundaryAfterFirstOrOverflow
)

// OutboundDeliveryEngine coordinates Octo's unified multi-segment text
// delivery pipeline: dual-limit Markdown splitting, >5 segment .md/.md.zip
// overflow with lead-in or inline fallback, 150ms inter-segment pacing,
// per-segment fresh write-boundary and live authorization callbacks, and
// deterministic UUIDv5 client_msg_no derivation.
type OutboundDeliveryEngine struct {
	adapter *Adapter
}

func (a *Adapter) outboundEngine() *OutboundDeliveryEngine {
	return &OutboundDeliveryEngine{adapter: a}
}

type segmentedDeliverySpec struct {
	Text                  string
	SplitOptions          octoSplitOptions
	PrecomputedSegments   []string
	StartIndex            int
	SkipInterSegmentDelay bool
	WriteBoundary         writeBoundaryMode

	AllowOverflow      bool
	ForceOverflow      bool
	TryOverflow        func(overflowCtx context.Context) (deliveredName, outcome string, err error)
	OnOverflowSent     func(ctx context.Context, deliveredName, leadIn string) error
	OnOverflowDenied   func(ctx context.Context, err error) error
	OnOverflowUnknown  func(ctx context.Context, err error) error
	OnOverflowFallback func(ctx context.Context)

	BeforeSegment  func(segCtx context.Context, segIdx, total int, seg string, isLeadIn, overflowAttempted bool) error
	SendSegment    func(segCtx context.Context, segIdx, total int, seg string, isLeadIn bool) (string, error)
	OnSegmentError func(segCtx context.Context, segIdx int, err error) error
	AfterSegment   func(ctx context.Context, segIdx int, receipt string) error
}

// deliverSegmentedText executes the shared Octo multi-segment text delivery
// pipeline for any outbound entry point (primary/collaborative replies,
// two-part replies, external relay receipts, manual replies, scheduled
// reports, and Web session bridges).
func (e *OutboundDeliveryEngine) deliverSegmentedText(
	ctx context.Context,
	spec segmentedDeliverySpec,
) (string, error) {
	segments := spec.PrecomputedSegments
	if len(segments) == 0 {
		segments = splitOctoSegments(spec.Text, spec.SplitOptions)
	}
	if len(segments) == 0 {
		return "", nil
	}

	startIdx := spec.StartIndex
	overflowAttempted := false
	isLeadIn := false

	if spec.AllowOverflow && spec.TryOverflow != nil && startIdx == 0 &&
		(spec.ForceOverflow || len(segments) > octoMaxInlineSegments) {
		overflowAttempted = true
		overflowCtx := ctx
		if spec.WriteBoundary == boundaryAfterFirstOrOverflow {
			overflowCtx = withNewWriteBoundary(ctx)
		}
		deliveredName, outcome, fErr := spec.TryOverflow(overflowCtx)
		switch outcome {
		case "sent":
			leadIn := buildOverflowLeadIn(spec.Text, deliveredName, spec.SplitOptions)
			if spec.OnOverflowSent != nil {
				if uErr := spec.OnOverflowSent(ctx, deliveredName, leadIn); uErr != nil {
					return "", uErr
				}
			}
			segments = []string{leadIn}
			isLeadIn = true
		case "denied":
			if spec.OnOverflowDenied != nil {
				return "", spec.OnOverflowDenied(ctx, fErr)
			}
			return "", fErr
		case "unknown":
			if spec.OnOverflowUnknown != nil {
				return "", spec.OnOverflowUnknown(ctx, fErr)
			}
			return "", fErr
		default:
			if spec.OnOverflowFallback != nil {
				spec.OnOverflowFallback(ctx)
			}
		}
	}

	var firstReceipt string
	for i := startIdx; i < len(segments); i++ {
		if i > startIdx && !spec.SkipInterSegmentDelay {
			if err := e.adapter.sleepSegmentDelay(ctx); err != nil {
				return firstReceipt, err
			}
		}
		if ctx.Err() != nil {
			return firstReceipt, ctx.Err()
		}

		segCtx := ctx
		switch spec.WriteBoundary {
		case boundaryAfterFirst:
			if i > startIdx {
				segCtx = withNewWriteBoundary(ctx)
			}
		case boundaryAfterFirstOrOverflow:
			if i > startIdx || overflowAttempted {
				segCtx = withNewWriteBoundary(ctx)
			}
		}

		if spec.BeforeSegment != nil {
			if err := spec.BeforeSegment(segCtx, i, len(segments), segments[i], isLeadIn, overflowAttempted); err != nil {
				return firstReceipt, err
			}
		}

		rcpt, err := spec.SendSegment(segCtx, i, len(segments), segments[i], isLeadIn)
		if err != nil {
			if spec.OnSegmentError != nil {
				err = spec.OnSegmentError(segCtx, i, err)
			}
			return firstReceipt, err
		}
		if firstReceipt == "" {
			firstReceipt = rcpt
		}
		if spec.AfterSegment != nil {
			if err := spec.AfterSegment(ctx, i, rcpt); err != nil {
				return firstReceipt, err
			}
		}
	}
	return firstReceipt, nil
}

// deliverSegmentedText is a convenience wrapper on Adapter delegating to the
// unified OutboundDeliveryEngine.
func (a *Adapter) deliverSegmentedText(ctx context.Context, spec segmentedDeliverySpec) (string, error) {
	return a.outboundEngine().deliverSegmentedText(ctx, spec)
}

// deterministicClientMsgNo derives a stable RFC 4122 UUIDv5 client_msg_no from
// seed and 0-based segment index so retries reuse identical platform keys
// without colliding across segments or distinct messages.
func deterministicClientMsgNo(seed string, segIdx int) string {
	key := seed
	if segIdx > 0 {
		key = fmt.Sprintf("%s:p%d", seed, segIdx+1)
	}
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(key)).String()
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
