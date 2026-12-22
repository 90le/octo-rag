package im

import (
	"context"
	"io"
	"sync"

	"github.com/Tencent/WeKnora/internal/octobusiness"

	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
)

// Only the verified DM may display original metadata until the service
// has a separate explicit audience grant. Message text cannot widen it.
func (r turnKnowledgeReader) CanShowCandidates() bool {
	return r.binding != nil && r.binding.msg.ChatType == ChatTypeDirect
}

type turnKnowledgeReader struct{ binding *octoExecutionBinding }

func (r turnKnowledgeReader) Revalidate(ctx context.Context) error {
	if r.binding == nil {
		return ErrScopeDenied
	}
	_, err := r.binding.recheck(ctx)
	return err
}

func (r turnKnowledgeReader) Read(ctx context.Context, k *types.Knowledge, index int, stage io.Writer) (types.KnowledgeOriginalRef, error) {
	if r.binding == nil || k == nil || r.binding.tenantID != k.TenantID {
		return types.KnowledgeOriginalRef{}, ErrScopeDenied
	}
	svc := r.binding.service
	return octointegration.NewStore(svc.db).ReadOriginal(ctx, svc.knowledgeService, k, index, stage)
}

type knowledgeOriginalSender interface {
	DeliverKnowledgeOriginal(context.Context, *IncomingMessage, string) (octobusiness.SessionArtifactResult, error)
}

type (
	knowledgeDeliveryKey   struct{}
	knowledgeDeliveryState struct {
		mu       sync.Mutex
		terminal bool
		message  string
	}
)

func (s *knowledgeDeliveryState) record(result octobusiness.SessionArtifactResult, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.terminal {
		return
	}
	if err != nil || result.Message == "" {
		s.message = "未能核实原件或收件范围，未确认发送。"
		return
	}
	s.terminal = result.Accepted || result.Uncertain
	s.message = result.Message
}

func (s *knowledgeDeliveryState) status() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.message
}
