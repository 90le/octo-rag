package im

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"path"
	"regexp"
	"strings"

	appservice "github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/types"
)

// This opt-in is intentionally narrower than general file questions. Only
// the native caption can select a published roster slot, never file text.
var textRevisionRequest = regexp.MustCompile(`^请?(?:让|由|交给)成员[ ]*([a-z][a-z0-9_]{0,47})[ ]*(?:修订|校对|润色)(?:这个|当前|此)?附件[，, ]*(?:并)?另存(?:为)?新版本(?:并|，)?(?:发给我|发送给我)[。！!]?$`)

func revisionMember(msg *IncomingMessage) string {
	if msg == nil || msg.Platform != platformOcto || msg.MessageType != MessageTypeFile || msg.FileKey == "" || msg.Quote != nil {
		return ""
	}
	m := textRevisionRequest.FindStringSubmatch(strings.TrimSpace(imQuestionText(msg)))
	if m == nil {
		return ""
	}
	return m[1]
}

type approvedTextKey struct{}

func withRevisionInput(ctx context.Context, msg *IncomingMessage, downloaded *imDownloadedAttachment, files types.MessageAttachments) context.Context {
	if revisionMember(msg) == "" || downloaded == nil || len(files) != 1 {
		return ctx
	}
	a, ok := types.InlineChannelReportAttachment(files[0])
	ext := strings.ToLower(path.Ext(a.FileName))
	if !ok || (ext != ".txt" && ext != ".md") || downloaded.fileName != a.FileName || a.FileSize != int64(len(downloaded.content)) ||
		string(downloaded.content) != a.Content || strings.ContainsRune(a.Content, 0) || safeIMOutputName(a.FileName) != a.FileName {
		return ctx
	}
	return context.WithValue(ctx, approvedTextKey{}, a)
}

func (s *Service) grantRevision(ctx context.Context, req *qaRequest, t *octoTeamTurn, plan *types.CollaborationConfig) (context.Context, error) {
	name := revisionMember(req.msg)
	if name == "" {
		return ctx, nil
	}
	b := req.octoBinding
	collector, ok := s.artifactCollector.(*appservice.ArtifactCollector)
	a, valid := ctx.Value(approvedTextKey{}).(types.MessageAttachment)
	if !ok || collector == nil || !valid || !b.teamOrigin() || req.scope == nil || plan == nil || t == nil || t.authorize == nil || !req.scope.AllowSandboxSkills || !req.scope.AllowFileDelivery ||
		len(plan.Members) != 1 || plan.Members[0].Name != name || plan.Members[0].AgentID == "" || len(plan.Members[0].SkillNames) == 0 ||
		!types.IMSandboxRequestsFromContext(ctx).Skills {
		return ctx, ErrScopeDenied
	}
	sum := sha256.Sum256([]byte(a.Content))
	grant := appservice.ChannelTextRevision{
		TenantID: b.tenantID, SessionID: b.sessionID, Member: name, AgentID: plan.Members[0].AgentID, InputHash: hex.EncodeToString(sum[:]),
		RevisionInput: func(check context.Context) (types.MessageAttachment, error) {
			if !t.mayExport(check) || t.authorize(check) != nil {
				return types.MessageAttachment{}, ErrScopeDenied
			}
			return a, nil
		},
	}
	return appservice.WithChannelTextRevision(ctx, collector, grant), nil
}
