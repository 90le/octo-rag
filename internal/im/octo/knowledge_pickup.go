package octo

import (
	"context"
	"errors"
	"net/http"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/types"
)

type (
	originalDeliveryKey  struct{}
	originalDeliveryPlan struct {
		source                 *im.IncomingMessage
		ref                    types.KnowledgeOriginalRef
		attachmentOnly, pickup bool
	}
)

func originalPlan(ctx context.Context) *originalDeliveryPlan {
	p, _ := ctx.Value(originalDeliveryKey{}).(*originalDeliveryPlan)
	return p
}

func (p *originalDeliveryPlan) unsupported(err error) bool {
	var status *apiStatusError
	tooLarge := errors.As(err, &status) && status.Status == http.StatusRequestEntityTooLarge
	if p == nil || (!errors.Is(err, errUnsupportedFileType) && !tooLarge) {
		return false
	}
	p.pickup = true
	return true
}

func (a *Adapter) originalPickupPayload(ctx context.Context, p *originalDeliveryPlan, target *im.IncomingMessage, key, no string) (map[string]any, error) {
	if p == nil || p.attachmentOnly || !p.pickup {
		return nil, im.ErrScopeDenied
	}
	scope, err := a.AuthorizeExecution(ctx, nil, target)
	if err != nil {
		return nil, im.ErrScopeDenied
	}
	link, err := im.PrepareOriginalPickup(ctx, a.db, a.channelID, key, no, p.source, target, scope, p.ref)
	if err != nil {
		return nil, err
	}
	return map[string]any{"type": 1, "content": "内部取件入口（请使用本企业账号登录，有效期一小时，转发不授予访问权）\n" + link}, nil
}
