package im

import (
	"context"
	"fmt"
	"math"

	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
)

// ReadOctoMaxAttachmentMB parses and validates max_attachment_mb from Octo
// channel credentials. When omitted, it returns the 20 MiB default.
// Explicit values must be whole numbers in [1, 100] MiB.
func ReadOctoMaxAttachmentMB(config map[string]interface{}) (int, error) {
	if config == nil {
		return types.DefaultIMAttachmentMB, nil
	}
	raw, exists := config["max_attachment_mb"]
	if !exists || raw == nil {
		return types.DefaultIMAttachmentMB, nil
	}
	var mb int
	switch v := raw.(type) {
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || math.Trunc(v) != v {
			return 0, fmt.Errorf("invalid Octo max_attachment_mb")
		}
		mb = int(v)
	case int:
		mb = v
	case int64:
		mb = int(v)
	default:
		return 0, fmt.Errorf("invalid Octo max_attachment_mb")
	}
	if mb < types.MinIMAttachmentMB || mb > types.MaxIMAttachmentMB {
		return 0, fmt.Errorf(
			"invalid Octo max_attachment_mb: must be between %d and %d",
			types.MinIMAttachmentMB,
			types.MaxIMAttachmentMB,
		)
	}
	return mb, nil
}

func effectiveIMAttachmentBytes(ctx context.Context) int64 {
	return types.EffectiveIMAttachmentBytes(ctx)
}

func effectiveIMAttachmentBatchBytes(ctx context.Context) int64 {
	return types.EffectiveIMAttachmentBatchBytes(ctx)
}

func effectiveIMProjectLimits(ctx context.Context) (maxProjectBytes, maxFileBytes int64) {
	return sandbox.EffectiveIMProjectLimits(ctx)
}
