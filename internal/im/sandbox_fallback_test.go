package im

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
)

type testSandboxPreparationError struct {
	stage string
	err   error
}

func (e *testSandboxPreparationError) Error() string                   { return "test error" }
func (e *testSandboxPreparationError) Unwrap() error                   { return e.err }
func (e *testSandboxPreparationError) SandboxPreparationStage() string { return e.stage }

func TestSandboxPreparationDiagnosticUsesOnlySafeLabels(t *testing.T) {
	for _, tc := range []struct {
		stage                 string
		err                   error
		wantStage, wantReason string
	}{
		{"reconcile", context.DeadlineExceeded, "reconcile", "timeout"},
		{"skills", types.ErrIMSandboxDenied, "skills", "denied"},
		{"sensitive detail", errors.New("secret"), "unknown", "unavailable"},
	} {
		stage, reason := sandboxPreparationDiagnostic(&testSandboxPreparationError{stage: tc.stage, err: tc.err})
		if stage != tc.wantStage || reason != tc.wantReason {
			t.Fatalf("unexpected diagnostic: %q %q", stage, reason)
		}
	}
}

func checkSandboxFallbackGuidance(ctx context.Context, t *testing.T) {
	t.Helper()
	st := imTurnStateFromContext(ctx)
	if st == nil || !st.sandboxUnavailable || strings.Count(st.executionContext, sandboxUnavailableGuidance) != 1 {
		t.Fatal("expected one internal sandbox degradation instruction")
	}
	for _, answer := range []string{"知识答案", "  请补充信息。\n", "本轮无法执行终端命令。"} {
		if got := appendSandboxUnavailableNotice(ctx, answer); got != answer {
			t.Fatalf("non-empty answer changed: %q", got)
		}
	}
	for _, answer := range []string{"", " \n\t", " " + imNoAnswerFallback + "\n"} {
		if got := appendSandboxUnavailableNotice(ctx, answer); got != sandboxUnavailableNotice {
			t.Fatalf("empty answer missing fallback: %q", got)
		}
	}
}

func TestMissingNamedSandboxFallsBackWithoutGrant(t *testing.T) {
	for _, request := range []types.IMSandboxRequests{{Shell: true}, {Skills: true}, {Shell: true, Skills: true}} {
		ctx := types.WithIMKnowledgeScope(context.Background(), []string{"allowed-kb"})
		ctx = types.WithIMSandboxRequests(ctx, request.Shell, request.Skills)
		degraded := missingSandboxFallback(ctx, true)
		if got := types.IMSandboxRequestsFromContext(degraded); got.Shell || got.Skills {
			t.Fatalf("sandbox request not cleared: %+v", got)
		}
		if _, ok := types.IMSandboxGrantFromContext(degraded); ok {
			t.Fatal("fallback created a sandbox grant")
		}
		config := types.RestrictIMAgentConfig(degraded, &types.AgentConfig{
			KnowledgeBases: []string{"other"}, SandboxConfigID: "cfg", SkillsEnabled: true,
		})
		if len(config.KnowledgeBases) != 1 || config.KnowledgeBases[0] != "allowed-kb" ||
			config.SandboxConfigID != "" || config.SkillsEnabled {
			t.Fatalf("unexpected authority after fallback: %+v", config)
		}
		checkSandboxFallbackGuidance(degraded, t)
		if missingSandboxFallback(ctx, false) != ctx {
			t.Fatal("fallback masked a missing grant for a named sandbox")
		}
	}
}

func TestSandboxPreparationFailureRetainsOnlyKnowledgeAuthority(t *testing.T) {
	ctx := types.WithIMKnowledgeScope(context.Background(), []string{"allowed-kb"})
	ctx = types.WithIMSandboxRequests(ctx, true, true)
	ctx = types.WithIMSandboxPolicy(ctx, "old-policy")
	ctx = types.WithIMSandboxGrant(ctx, types.IMSandboxGrant{
		SessionID: "s", TenantID: 7, ConfigID: "cfg", AllowShell: true, AllowSkills: true,
		Revalidate: func(context.Context) error { return nil },
	})
	degraded, active, err := prepareSandboxOrContinue(ctx, func(context.Context) (context.Context, error) {
		return nil, errors.New("docker unavailable")
	})
	if err != nil || active || degraded == nil {
		t.Fatalf("degradation failed: active=%v err=%v", active, err)
	}
	if _, ok := types.IMSandboxGrantFromContext(degraded); ok {
		t.Fatal("sandbox grant survived degradation")
	}
	if req := types.IMSandboxRequestsFromContext(degraded); req.Shell || req.Skills ||
		types.IMSandboxPolicyFromContext(degraded) != "" {
		t.Fatal("sandbox request or policy survived degradation")
	}
	config := types.RestrictIMAgentConfig(
		degraded,
		&types.AgentConfig{KnowledgeBases: []string{"other"}, SandboxConfigID: "cfg", SkillsEnabled: true},
	)
	if len(config.KnowledgeBases) != 1 || config.KnowledgeBases[0] != "allowed-kb" || config.SandboxConfigID != "" ||
		config.SkillsEnabled {
		t.Fatalf("unexpected degraded config: %+v", config)
	}
	checkSandboxFallbackGuidance(degraded, t)
	checkSandboxFallbackGuidance(withIMTurnState(degraded, markSandboxUnavailable), t)
	if _, ok := types.IMSandboxGrantFromContext(ctx); !ok {
		t.Fatal("parent context was changed")
	}
}

func TestSandboxFallbackDeliversKnowledgeAnswerInBothOutputModes(t *testing.T) {
	for _, stream := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			ctx := types.WithIMKnowledgeScope(context.Background(), []string{"kb"})
			ctx = types.WithIMSandboxRequests(ctx, true, false)
			ctx = types.WithIMSandboxGrant(
				ctx,
				types.IMSandboxGrant{
					SessionID:  "session",
					TenantID:   7,
					ConfigID:   "cfg",
					AllowShell: true,
					Revalidate: func(context.Context) error { return nil },
				},
			)
			ctx, _, err := prepareSandboxOrContinue(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			result := startQAExitHandler(ctx, stream, true, func(callCtx context.Context, bus *event.EventBus) error {
				if _, granted := types.IMSandboxGrantFromContext(callCtx); granted ||
					!types.HasIMKnowledgeScope(callCtx) {
					return errors.New("unexpected authority in knowledge QA")
				}
				if err := bus.Emit(callCtx, event.Event{Type: event.EventAgentFinalAnswer, Data: event.
					AgentFinalAnswerData{Content: "知识答案", Done: true}}); err != nil {
					return err
				}
				return bus.Emit(
					callCtx,
					event.Event{Type: event.EventAgentComplete, Data: event.AgentCompleteData{FinalAnswer: "知识答案"}},
				)
			})
			checkQAExitResult(t, result, stream, false, "知识答案")
			empty := startQAExitHandler(ctx, stream, true, func(context.Context, *event.EventBus) error {
				return nil
			})
			checkQAExitResult(t, empty, stream, false, sandboxUnavailableNotice)
			if got := formatIMOutboundAnswerOrFallback(ctx, "", nil); got != sandboxUnavailableNotice {
				t.Fatalf("unexpected empty outbound answer: %q", got)
			}
			if got := formatIMOutboundAnswerOrFallback(ctx, "知识答案", nil); got != "知识答案" {
				t.Fatalf("outbound answer changed: %q", got)
			}
		})
	}
}

func TestSandboxPreparationDoesNotBypassRevocationOrCancellation(t *testing.T) {
	denied := errors.New("scope denied")
	ctx := types.WithIMSandboxGrant(context.Background(), types.IMSandboxGrant{
		SessionID: "s", TenantID: 7, ConfigID: "cfg", AllowShell: true,
		Revalidate: func(context.Context) error { return denied },
	})
	if _, _, err := prepareSandboxOrContinue(ctx, nil); !errors.Is(err, denied) {
		t.Fatalf("revoked scope was allowed: %v", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err := prepareSandboxOrContinue(canceled, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled request continued: %v", err)
	}
}

func TestSandboxPreparationDoesNotDegradeWhenStopUnconfirmed(t *testing.T) {
	ctx := types.WithIMSandboxGrant(context.Background(), types.IMSandboxGrant{
		SessionID: "s", TenantID: 7, ConfigID: "cfg", AllowShell: true,
		Revalidate: func(context.Context) error { return nil },
	})
	degraded, active, err := prepareSandboxOrContinue(ctx, func(context.Context) (context.Context, error) {
		return nil, errors.Join(errors.New("stop failed"), sandbox.ErrIMStopUnconfirmed)
	})
	if !errors.Is(err, sandbox.ErrIMStopUnconfirmed) || active || degraded != nil {
		t.Fatalf("unconfirmed stop must fail closed: degraded=%v active=%v err=%v", degraded, active, err)
	}
}

func TestSandboxPreparationSuccessPreservesGrant(t *testing.T) {
	ctx := types.WithIMSandboxGrant(context.Background(), types.IMSandboxGrant{
		SessionID: "s", TenantID: 7, ConfigID: "cfg", AllowShell: true,
		Revalidate: func(context.Context) error { return nil },
	})
	prepared, active, err := prepareSandboxOrContinue(
		ctx,
		func(ctx context.Context) (context.Context, error) { return ctx, nil },
	)
	if err != nil || !active {
		t.Fatalf("successful preparation failed: %v", err)
	}
	if _, ok := types.IMSandboxGrantFromContext(prepared); !ok ||
		appendSandboxUnavailableNotice(prepared, "ok") != "ok" || appendSandboxUnavailableNotice(prepared, "") != "" {
		t.Fatal("successful preparation changed authority or added a notice")
	}
}

func TestSandboxPreparationFailureCountsOnlyActualDegradation(t *testing.T) {
	count := func(stage, reason string) uint64 {
		for _, item := range RuntimeSandboxPreparationFailures() {
			if item.Stage == stage && item.Reason == reason {
				return item.Count
			}
		}
		return 0
	}
	before := count("skills", "timeout")
	ctx := types.WithIMSandboxGrant(context.Background(), types.IMSandboxGrant{
		SessionID: "s", TenantID: 7, ConfigID: "cfg", AllowSkills: true,
		Revalidate: func(context.Context) error { return nil },
	})
	_, active, err := prepareSandboxOrContinue(ctx, func(context.Context) (context.Context, error) {
		return nil, &testSandboxPreparationError{stage: "skills", err: context.DeadlineExceeded}
	})
	if err != nil || active || count("skills", "timeout") != before+1 {
		t.Fatalf("degradation not counted: active=%v err=%v", active, err)
	}
	ctx = types.WithIMSandboxGrant(context.Background(), types.IMSandboxGrant{
		SessionID: "s", TenantID: 7, ConfigID: "cfg", AllowSkills: true,
		Revalidate: func(context.Context) error { return errors.New("revoked") },
	})
	_, _, err = prepareSandboxOrContinue(ctx, func(context.Context) (context.Context, error) {
		return nil, &testSandboxPreparationError{stage: "skills", err: context.DeadlineExceeded}
	})
	if err == nil {
		t.Fatal("expected revoked request to fail")
	}
	if count("skills", "timeout") != before+1 {
		t.Fatal("revoked request counted as degradation")
	}
}

func TestSandboxPreparationFailureLabelsAreBounded(t *testing.T) {
	recordSandboxPreparationFailure("/secret/user", "token")
	for _, item := range RuntimeSandboxPreparationFailures() {
		if strings.Contains(item.Stage, "secret") || strings.Contains(item.Reason, "token") {
			t.Fatalf("unsafe label: %+v", item)
		}
	}
}
