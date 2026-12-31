package types

import "context"

// Default and valid bounds for Octo IM direct attachment limits.
const (
	DefaultIMAttachmentMB = 20
	MinIMAttachmentMB     = 1
	MaxIMAttachmentMB     = 100

	DefaultIMAttachmentBytes      int64 = DefaultIMAttachmentMB << 20
	MinIMAttachmentBytes          int64 = MinIMAttachmentMB << 20
	MaxIMAttachmentBytes          int64 = MaxIMAttachmentMB << 20
	DefaultIMAttachmentBatchBytes int64 = 40 << 20
)

// IMProjectLimits carries the dynamically derived per-turn active-project and
// single-file byte limits for an IM session workspace. Zero fields fall back
// to built-in defaults (384 MiB total, 100 MiB per file).
type IMProjectLimits struct {
	MaxProjectBytes int64
	MaxFileBytes    int64
}

type (
	imAttachmentLimitKey struct{}
	imProjectLimitsKey   struct{}
)

// WithIMAttachmentLimit attaches the channel's configured single-attachment
// direct-delivery limit in bytes to ctx. Values outside [1 MiB, 100 MiB] are
// normalized to the 20 MiB default.
func WithIMAttachmentLimit(ctx context.Context, maxBytes int64) context.Context {
	if ctx == nil {
		return nil
	}
	if maxBytes < MinIMAttachmentBytes || maxBytes > MaxIMAttachmentBytes {
		maxBytes = DefaultIMAttachmentBytes
	}
	return context.WithValue(ctx, imAttachmentLimitKey{}, maxBytes)
}

// IMAttachmentLimitFromContext returns the attached single-attachment limit in
// bytes, or 0 when none was set.
func IMAttachmentLimitFromContext(ctx context.Context) int64 {
	if ctx == nil {
		return 0
	}
	if limit, ok := ctx.Value(imAttachmentLimitKey{}).(int64); ok && limit >= MinIMAttachmentBytes && limit <= MaxIMAttachmentBytes {
		return limit
	}
	return 0
}

// EffectiveIMAttachmentBytes returns the effective single-attachment limit in
// bytes, defaulting to 20 MiB when unset.
func EffectiveIMAttachmentBytes(ctx context.Context) int64 {
	if limit := IMAttachmentLimitFromContext(ctx); limit > 0 {
		return limit
	}
	return DefaultIMAttachmentBytes
}

// EffectiveIMAttachmentBatchBytes returns the effective per-turn attachment
// batch limit: max(40 MiB, 2 * EffectiveIMAttachmentBytes(ctx)).
func EffectiveIMAttachmentBatchBytes(ctx context.Context) int64 {
	return max(DefaultIMAttachmentBatchBytes, 2*EffectiveIMAttachmentBytes(ctx))
}

// WithIMProjectLimits attaches the dynamically derived active-project and
// single-file byte limits to ctx.
func WithIMProjectLimits(ctx context.Context, limits IMProjectLimits) context.Context {
	if ctx == nil {
		return nil
	}
	return context.WithValue(ctx, imProjectLimitsKey{}, limits)
}

// IMProjectLimitsFromContext returns the attached IM project limits, if any.
func IMProjectLimitsFromContext(ctx context.Context) (IMProjectLimits, bool) {
	if ctx == nil {
		return IMProjectLimits{}, false
	}
	limits, ok := ctx.Value(imProjectLimitsKey{}).(IMProjectLimits)
	return limits, ok && (limits.MaxProjectBytes > 0 || limits.MaxFileBytes > 0)
}
