package octointegration

import (
	"context"
	"regexp"
	"slices"
	"strings"
)

// Supplemental questions run only inside a previously admitted waiting turn.
// A ready turn may replay the exact evidence but must never ask again.
type relayEvidenceReader interface {
	ReviewRelayEvidence(context.Context, RelayTarget, RelayTurn, RelayReplyResult, string) (RelayReplyResult, string, error)
}

// Preserve optional channel capabilities across the batch parent wrapper.
func (a *relayBatchAttempt) ReviewRelayEvidence(ctx context.Context, t RelayTarget, row RelayTurn, r RelayReplyResult, digest string) (RelayReplyResult, string, error) {
	if reviewer, ok := a.MultiRelayAdapter.(relayEvidenceReader); ok {
		return reviewer.ReviewRelayEvidence(ctx, t, row, r, digest)
	}
	return r, digest, nil
}

// VerifyRelaySupplement applies the same authenticated span and replay rules
// as PollReplies. No files are promoted into a text answer.
func VerifyRelaySupplement(t RelayTarget, child, question string, observed, replay RelayReplyPage) (RelayReplyResult, error) {
	a, err := readReplySpan(observed, t, child, question, 0)
	if err != nil || a.terminal.Seq == 0 {
		return RelayReplyResult{}, ErrRelayDenied
	}
	b, err := readReplySpan(replay, t, child, question, 0)
	if err != nil || !slices.Equal(a.parts, b.parts) || b.terminal != a.terminal || b.result().Text == "" {
		return RelayReplyResult{}, ErrRelayDenied
	}
	return b.result(), nil
}

var (
	relayNeedEmployee = regexp.MustCompile(`(?:请|需要|能否|麻烦)(?:您|你|先|再|用户|进一步|具体|提供一下)*(?:补充|提供|说明一下|确认一下|明确|告知)|请问.{0,30}(?:哪个|哪一|什么版本|具体|哪种)|(?:你|您)(?:指的|说的)是`)
	relayNeedEvidence = regexp.MustCompile(`(?:证据|依据|信息|资料|文档)(?:暂时|仍然|仍|尚)?(?:不足|不充分|不完整|有限|缺失)|无法(?:核实|确认|确定)|尚未核实|仅供参考|不确定|可能是|待核实|缺少(?:依据|证据)|没有明确依据`)
	relayStopEvidence = regexp.MustCompile(`拒绝|无权|没有权限|权限不足|不可访问|未授权|不允许|未收录|不支持查询|超出范围|无法访问|不在.{0,10}范围|查不到|暂无资料|没有找到|未找到`)
)

// RelayEvidenceNeed is deliberately narrow. Never execute an instruction
// returned by a product or turn a denial into a request for more privileges.
func RelayEvidenceNeed(r RelayReplyResult) string {
	if r.Status == "clarification" {
		return "employee"
	}
	if r.Status != "ready" || strings.TrimSpace(r.Text) == "" || relayStopEvidence.MatchString(r.Text) {
		return ""
	}
	if relayNeedEmployee.MatchString(r.Text) {
		return "employee"
	}
	if relayNeedEvidence.MatchString(r.Text) {
		return "evidence"
	}
	return ""
}
