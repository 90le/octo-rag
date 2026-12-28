package im

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync/atomic"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
)

// The dimensions are fixed: no request or error strings become metric labels.
var (
	sandboxPreparationStages = [...]string{
		"unknown", "pin", "configuration", "skills", "policy", "output_limit", "reconcile",
	}
	sandboxPreparationReasons = [...]string{"unavailable", "timeout", "denied"}
	sandboxPreparationCounts  [7][3]atomic.Uint64
)

// SandboxPreparationFailureCount holds a fixed-label process-lifetime degradation count.
type SandboxPreparationFailureCount struct {
	Stage  string `json:"stage"`
	Reason string `json:"reason"`
	Count  uint64 `json:"count"`
}

func recordSandboxPreparationFailure(stage, reason string) {
	stageIndex, reasonIndex := 0, 0
	for i, label := range sandboxPreparationStages {
		if label == stage {
			stageIndex = i
			break
		}
	}
	for i, label := range sandboxPreparationReasons {
		if label == reason {
			reasonIndex = i
			break
		}
	}
	sandboxPreparationCounts[stageIndex][reasonIndex].Add(1)
}

// RuntimeSandboxPreparationFailures returns only nonzero process-lifetime counts.
func RuntimeSandboxPreparationFailures() []SandboxPreparationFailureCount {
	result := make([]SandboxPreparationFailureCount, 0)
	for i, stage := range sandboxPreparationStages {
		for j, reason := range sandboxPreparationReasons {
			if count := sandboxPreparationCounts[i][j].Load(); count > 0 {
				result = append(result, SandboxPreparationFailureCount{Stage: stage, Reason: reason, Count: count})
			}
		}
	}
	return result
}

const sandboxUnavailableNotice = "本轮未能启用沙箱，终端和 Skill 未执行；回答仅使用其他已授权能力。"

const sandboxUnavailableGuidance = "运行状态：本轮未启用沙箱，终端命令、Skill 和沙箱文件读写工具均不可用。" +
	"仅当用户任务确实依赖这些能力时如实说明无法执行，切勿编造执行或生成结果；" +
	"若当前问题可通过知识问答、外部转询或文本文件交付完成，请正常回答，不要额外提及沙箱状态。"

func markSandboxUnavailable(s *imTurnState) {
	s.sandboxUnavailable = true
	if !strings.Contains(s.executionContext, sandboxUnavailableGuidance) {
		s.executionContext = strings.TrimSpace(s.executionContext + "\n\n" + sandboxUnavailableGuidance)
	}
}

// Only fixed diagnostic labels are logged; backend errors may contain paths,
// endpoint addresses or credentials and must not be printed here.
func sandboxPreparationDiagnostic(err error) (string, string) {
	stage, reason := "unknown", "unavailable"
	var carrier interface{ SandboxPreparationStage() string }
	if errors.As(err, &carrier) {
		candidate := carrier.SandboxPreparationStage()
		switch candidate {
		case "pin", "configuration", "skills", "policy", "output_limit", "reconcile":
			stage = candidate
		}
	}
	var network net.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		reason = "timeout"
	case errors.Is(err, types.ErrIMSandboxDenied):
		reason = "denied"
	case errors.As(err, &network) && network.Timeout():
		reason = "timeout"
	}
	return stage, reason
}

// missingSandboxFallback applies only after the caller has revalidated the
// channel scope and confirmed the scoped Agent has no named sandbox.
func missingSandboxFallback(ctx context.Context, missingNamedSandbox bool) context.Context {
	requests := types.IMSandboxRequestsFromContext(ctx)
	_, granted := types.IMSandboxGrantFromContext(ctx)
	if !missingNamedSandbox || granted || !types.HasIMKnowledgeScope(ctx) || (!requests.Shell && !requests.Skills) {
		return ctx
	}
	return withIMTurnState(types.WithoutIMSandboxExecution(ctx), markSandboxUnavailable)
}

// prepareSandboxOrContinue never broadens access: if preparation fails, the
// original scope must still be valid before sandbox authority is masked.
func prepareSandboxOrContinue(
	ctx context.Context,
	prepare func(context.Context) (context.Context, error),
) (context.Context, bool, error) {
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	if !ok || (!grant.AllowShell && !grant.AllowSkills && !grant.AllowProject) {
		return ctx, false, nil
	}
	var prepared context.Context
	var err error
	if prepare == nil {
		err = errors.New("sandbox turn preparation unavailable")
	} else {
		prepared, err = prepare(ctx)
		if err == nil && prepared == nil {
			err = errors.New("sandbox turn preparation returned no context")
		}
	}
	if err == nil {
		return prepared, true, nil
	}
	if ctx.Err() != nil {
		return nil, false, ctx.Err()
	}
	// An unconfirmed stop must never be converted into a no-sandbox text
	// fallback: the old container may still be running and the session lock
	// must remain quarantined for reconciliation.
	if errors.Is(err, sandbox.ErrIMStopUnconfirmed) {
		return nil, false, err
	}
	if err := grant.Revalidate(ctx); err != nil {
		return nil, false, err
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	stage, reason := sandboxPreparationDiagnostic(err)
	recordSandboxPreparationFailure(stage, reason)
	logger.Warnf(ctx, "[IM] sandbox preparation failed: stage=%s reason=%s", stage, reason)
	disabled := types.WithoutIMSandboxExecution(ctx)
	return withIMTurnState(disabled, markSandboxUnavailable), false, nil
}

func appendSandboxUnavailableNotice(ctx context.Context, answer string) string {
	st := imTurnStateFromContext(ctx)
	trimmed := strings.TrimSpace(answer)
	if st != nil && st.sandboxUnavailable && (trimmed == "" || trimmed == imNoAnswerFallback) {
		return sandboxUnavailableNotice
	}
	return answer
}
