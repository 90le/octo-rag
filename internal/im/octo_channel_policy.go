package im

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

// Platform behavior is fixed at compile time. Channel ownership and sandbox
// access always come from the trusted channel and the authorized execution scope.
const platformOcto Platform = "octo"

// ErrChannelConflict reports that a channel was modified after the revision
// the editor loaded. The caller must reload instead of overwriting it.
var ErrChannelConflict = errors.New("channel changed; reload before saving")

// parseChannelRevision decodes the RFC3339Nano updated_at token returned by
// the channel read/preview endpoints. Malformed revisions fail closed.
func parseChannelRevision(raw string) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, nil
	}
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}, ErrChannelConflict
	}
	return parsed.UTC(), nil
}

func (ch *IMChannel) isOcto() bool {
	return Platform(ch.Platform) == platformOcto
}

// Capture the receiving adapter's identity, even when its channel row is
// refreshed while the message waits for execution.
func (ch *IMChannel) snapshotAdapterIdentity(msg *IncomingMessage) {
	if ch.isOcto() {
		msg.octoIdentity = append([]byte(nil), ch.Credentials...)
		msg.octoIdentityGeneration = ch.OwnerIdentityGeneration
	}
}

// Invoked only after authorizeExecution succeeds. Direct handling may not have
// passed through an adapter callback; never overwrite an existing snapshot.
func (ch *IMChannel) applyExecutionScope(msg *IncomingMessage, scope *ExecutionScope) error {
	msg.executionScope = scope
	if msg.octoIdentity == nil {
		ch.snapshotAdapterIdentity(msg)
	}
	if scope != nil && scope.SenderName != "" {
		msg.UserName = scope.SenderName
	}
	if ch.isOcto() {
		if _, ok := octoCanonicalSubarea(msg); !ok {
			return ErrScopeDenied
		}
	}
	if ch.isOcto() && ch.SessionMode == string(SessionModeThread) {
		return errors.New("per-user sessions are required within each Octo group or subarea")
	}
	return nil
}

func (ch *IMChannel) sameRuntimeIdentity(fresh *IMChannel) bool {
	return (!ch.isOcto() || octoOwnerGenerationMatches(ch.OwnerIdentityGeneration, fresh.OwnerIdentityGeneration)) &&
		equalChannelRuntimeCredentials(ch.Platform, ch.Credentials, fresh.Credentials)
}

func (msg *IncomingMessage) hasOctoIdentity() bool {
	return msg.Platform == platformOcto && msg.octoIdentity != nil
}

// The legacy Octo lookup still partitions mappings by channel. Messages with
// a snapshot use resolveOctoIdentitySession and its locked generation check.
func (platform Platform) scopeUserSession(query *gorm.DB, channelID string) *gorm.DB {
	if platform == platformOcto {
		return query.Where("im_channel_id = ?", channelID)
	}
	return query.Where("thread_id = ''")
}

func (req *qaRequest) needsSessionTurnLock() bool {
	return req.channel != nil && req.channel.isOcto() && req.scope != nil && req.session != nil &&
		(req.scope.AllowFileDelivery || req.scope.AllowOriginalDelivery || req.scope.AllowSandboxShell ||
			req.scope.AllowSandboxSkills || req.scope.AllowProject)
}

func (ch *IMChannel) shouldNotifyQueue() bool {
	return !ch.isOcto()
}

func (msg *IncomingMessage) platformEmptyHint(rawType string) (string, bool) {
	if msg.Platform != platformOcto {
		return "", false
	}
	if rawType == "audio" {
		return "收到的是语音文件，小丘暂不能直接处理。请先用 Octo 转成文字再发送。", true
	}
	if rawType != "video" && msg.Extra["octo_addressed"] == "true" {
		return "请补充你想问的问题，或附上图片／文件。", true
	}
	return "", false
}

// Both streaming and blocking replies must withhold unconfirmed file claims.
func (s *Service) finalizeIMArtifacts(ctx context.Context, msg *types.Message, answer string, completed bool) string {
	var notice string
	if stage, _ := ctx.Value(textOutputKey{}).(*textOutputStage); stage != nil {
		stage.mu.Lock()
		stage.closed = true
		if stage.saveFailed {
			notice = "\n\n部分文本附件未能确认保存，未发送这些附件。"
		}
		if stage.uncertain {
			notice += "\n\n文本附件发送状态待核实，请先检查会话。"
		}
		stage.mu.Unlock()
	}
	if active, _ := ctx.Value(imProjectTurnActiveKey{}).(bool); active {
		// A project turn performs its own ordered output collection before the
		// project seal. Never run the generic sandbox collector or external
		// sender again after that barrier has closed.
		if finished, _ := ctx.Value(imProjectTurnFinishedKey{}).(bool); finished && completed {
			if committed, _ := ctx.Value(imProjectOutputCommittedKey{}).(bool); committed {
				return answer + notice
			}
			if guarded, _ := ctx.Value(imOctoArtifactGuardKey{}).(bool); guarded &&
				(imSandboxLink.MatchString(answer) || imBareSandboxLink.MatchString(answer) ||
					octobusiness.HasDeliveredFile(ctx)) {
				return imUnconfirmedArtifactAnswer(answer) + notice
			}
			return answer + notice
		}
		if guarded, _ := ctx.Value(imOctoArtifactGuardKey{}).(bool); guarded && completed {
			return imUnconfirmedArtifactAnswer(answer) + notice
		}
		return answer
	}
	if event.CheckCompletionEvidence(ctx) != nil {
		if msg != nil {
			msg.WithholdDerivedOutput()
			return msg.Content
		}
		return imErrorFallback
	}
	if private, _ := ctx.Value(privateOriginalTurn{}).(bool); private {
		return PrivateOriginalNotice
	}
	if completed {
		plan, e := currentTeamPlan(ctx)
		if e != nil {
			return imUnconfirmedArtifactAnswer(answer)
		}
		if plan != nil {
			group, readErr := plan.read(ctx)
			if readErr != nil || msg == nil || plan.message != msg.ID {
				return imUnconfirmedArtifactAnswer(answer)
			}
			stage, _ := ctx.Value(textOutputKey{}).(*textOutputStage)
			if detail := s.flushGoalText(ctx, plan, stage, group.FilesAllowed()); detail != "" {
				notice += detail
				answer = imUnconfirmedArtifactAnswer(answer)
			}
			if !group.FilesAllowed() {
				return imUnconfirmedArtifactAnswer(answer) + notice
			}
			if plan.revision > 0 {
				// Sandbox files in the shared root workspace cannot prove
				// which plan created them. Only retained child runs and
				// versioned text originals are eligible after a revision.
				if summary, ok := s.deliverTeamOutputs(ctx, msg); ok {
					return imUnconfirmedArtifactAnswer(answer) + "\n\n" + summary + notice
				}
				return imUnconfirmedArtifactAnswer(answer) + notice
			}
		}
		result := s.finishIMArtifactTurn(ctx, msg, answer)
		if summary, ok := s.deliverTeamOutputs(ctx, msg); ok {
			result = imUnconfirmedArtifactAnswer(answer) + "\n\n" + summary
		}
		if detail, ok := s.deliverExternalFiles(ctx, msg, plan); ok {
			result = imUnconfirmedArtifactAnswer(result) + "\n\n" + detail
		}
		return result + notice
	}
	if guarded, _ := ctx.Value(imOctoArtifactGuardKey{}).(bool); guarded {
		return imUnconfirmedArtifactAnswer(answer) + notice
	}
	return answer
}

func (row *ChannelWithAgent) attachPrivateSummary(role types.TenantRole) {
	if Platform(row.Platform) != platformOcto || !role.HasPermission(types.TenantRoleAdmin) {
		return
	}
	cfg, err := ParseCredentials(row.Credentials)
	if err != nil {
		return
	}
	policy, err := ReadOctoPrivatePolicy(&IMChannel{KnowledgeBaseID: row.KnowledgeID}, cfg)
	if err == nil {
		summary := policy.summary()
		row.PrivateAccess = &summary
	}
}

// updateOctoChannel checks the preview generation and reports whether the
// channel runtime should be restarted. Only the caller manages its lifecycle.
// expectedRevision, when non-zero, is compared against the freshly loaded row
// before the conditional UPDATE; the persisted timestamp is read back so the
// returned revision matches PostgreSQL/SQLite storage precision.
func (s *Service) updateOctoChannel(channel *IMChannel, expectedRevision time.Time) (restart bool, err error) {
	before, err := s.GetChannelByIDAndTenant(channel.ID, channel.TenantID)
	if err != nil {
		return false, err
	}
	strict := !expectedRevision.IsZero()
	guard := expectedRevision
	if !strict {
		guard = channel.UpdatedAt
	}
	if !before.UpdatedAt.Equal(guard) {
		if strict {
			return false, ErrChannelConflict
		}
		return false, ErrOctoPrivatePreview
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	if !now.After(before.UpdatedAt.UTC()) {
		now = before.UpdatedAt.UTC().Truncate(time.Microsecond).Add(time.Microsecond)
	}
	changes := map[string]any{
		"name": channel.Name, "agent_id": channel.AgentID, "enabled": channel.Enabled, "mode": channel.Mode,
		"output_mode": channel.OutputMode, "locale": channel.Locale, "knowledge_base_id": channel.KnowledgeBaseID,
		"bot_identity": channel.BotIdentity, "session_mode": channel.SessionMode, "updated_at": now,
	}
	// Credentials are written only by a save that changes them. A row this
	// request could not decrypt (rotated key), or one rotated concurrently,
	// must not be replaced with whatever the request happened to load.
	if !bytes.Equal(before.Credentials, channel.Credentials) {
		credentials, err := octoTeamCredentialsUpdate(s.db.Name(), before.Credentials, channel.Credentials)
		if err != nil {
			return false, err
		}
		changes["credentials"] = credentials
	}
	write := s.db.Model(channel).Where("tenant_id = ? AND updated_at = ?", channel.TenantID, before.UpdatedAt).
		Updates(changes)
	if write.Error != nil {
		return false, write.Error
	}
	if write.RowsAffected != 1 {
		if strict {
			return false, ErrChannelConflict
		}
		return false, ErrOctoPrivatePreview
	}
	if err := s.db.First(channel, "id = ?", channel.ID).Error; err != nil {
		return false, err
	}
	if sameChannelRuntimeConfig(before, channel) {
		if !channel.Enabled || s.channelRuntimeStatus(channel.ID, channel.Enabled).State != "stopped" {
			return false, nil
		}
	}

	return true, nil
}
