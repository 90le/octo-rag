package octo

import (
	"context"
	"io"
	"net/http"
	"strings"

	"github.com/Tencent/WeKnora/internal/im"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
)

type attachmentOffer struct {
	Ref  string `json:"ref"`
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// Only the verified reply and a fresh native read can register an original.
// A model never receives the URL or chooses the native sender or file ID.
func (f *relayChannel) attachmentOffers(ctx context.Context, t oi.RelayTarget, files []oi.RelayFile) []attachmentOffer {
	if f.in.RegisterFile == nil || f.in.Scope == nil || !f.in.Scope.AllowFileDelivery || ctx.Err() != nil {
		return nil
	}
	var out []attachmentOffer
	for _, file := range files {
		if file.ID == "" || file.Proof == "" || file.Question == "" || file.Seq < 2 || !relayChild(file.Child) || file.Size < 0 || file.Size > maxAttachmentBytes {
			continue
		}
		candidate := im.ExternalAgentFile{Name: file.Name, Size: file.Size, TargetID: t.ID, Revision: t.Revision, Proof: relayKey(t.ID, file.Child, file.Question, file.ID, file.Proof)}
		candidate.Check = func(c context.Context) error { return f.CheckRelayOrigin(c, t, f.origin) }
		candidate.Read = func(c context.Context) ([]byte, error) { return f.readExternalFile(c, t, file) }
		if ref := f.in.RegisterFile(candidate); ref != "" {
			out = append(out, attachmentOffer{ref, file.Name, file.Size})
		}
	}
	return out
}

func (f *relayChannel) readExternalFile(ctx context.Context, t oi.RelayTarget, file oi.RelayFile) ([]byte, error) {
	n, err := f.native(ctx, t)
	if err != nil {
		return nil, err
	}
	start, err := n.startSeq(ctx, t, file.Child, file.Question)
	if err != nil || start >= file.Seq {
		return nil, oi.ErrRelayDenied
	}
	page, err := n.Adapter.ReadRelayPage(ctx, t.GroupID, file.Child, file.Seq-1)
	if err != nil || len(page) == 0 {
		return nil, oi.ErrRelayDenied
	}
	m := page[0]
	if m.Type != 8 || m.ID != file.ID || m.SenderID != t.BotUID || m.Seq != file.Seq || m.addressedElsewhere(n.Adapter.uid) ||
		(m.QuoteID != "" && m.QuoteID != file.Question) || m.fileSize != file.Size || m.fileName != file.Name || relayKey(m.fileURL) != file.Proof {
		return nil, oi.ErrRelayDenied
	}
	url, err := resolveOctoCDNURL(m.fileURL)
	if err != nil || n.verify(ctx, t) != nil {
		return nil, oi.ErrRelayDenied
	}
	stream, _, err := n.Adapter.DownloadFile(ctx, &im.IncomingMessage{FileKey: url, FileName: file.Name, FileSize: file.Size})
	if err != nil {
		return nil, oi.ErrRelayDenied
	}
	defer func() { _ = stream.Close() }()
	data, err := io.ReadAll(io.LimitReader(stream, maxAttachmentBytes+1))
	if err != nil || len(data) == 0 || len(data) > maxAttachmentBytes || (file.Size > 0 && int64(len(data)) != file.Size) || n.verify(ctx, t) != nil {
		return nil, oi.ErrRelayDenied
	}
	return data, nil
}

// CheckExternalOriginal verifies a retained copy under the current actor,
// scope and audience. A saved message pointer grants no durable access.
func (a *Adapter) CheckExternalOriginal(ctx context.Context, agent, scope, origin, user, target string, revision int64) error {
	if a.db == nil || a.api == nil || agent == "" || user == "" || scope == "" || target == "" || revision < 1 {
		return oi.ErrRelayDenied
	}
	role := relayRoleDM
	if origin == "" {
		if scope != "dm:"+user || user == a.uid || strings.HasSuffix(user, "_bot") || !a.dmRelayAllowed(ctx, agent, scope) {
			return oi.ErrRelayDenied
		}
		current, err := a.AuthorizeExecution(ctx, nil, &im.IncomingMessage{Platform: Platform, ChatType: im.ChatTypeDirect, UserID: user})
		if err != nil || current == nil || current.ScopeID != scope || !current.AllowFileDelivery {
			return oi.ErrRelayDenied
		}
	} else {
		if strings.HasPrefix(scope, "dm:") {
			return oi.ErrRelayDenied
		}
		var rows []struct {
			UID   string `json:"uid"`
			Robot *int   `json:"robot"`
			Role  *int   `json:"role"`
		}
		if a.api.request(ctx, http.MethodGet, "/v1/bot/groups/"+origin+"/members", nil, &rows) != nil {
			return oi.ErrRelayDenied
		}
		role = ""
		for _, m := range rows {
			if m.UID != user {
				continue
			}
			if role != "" || m.Robot == nil || *m.Robot != 0 || m.Role == nil || *m.Role < 0 || *m.Role > 2 {
				return oi.ErrRelayDenied
			}
			role = [...]string{"member", "owner", "admin"}[*m.Role]
		}
		if role == "" {
			return oi.ErrRelayDenied
		}
	}
	store := oi.NewStore(a.db)
	var current types.CustomAgent
	if a.db.WithContext(ctx).Where("tenant_id=? AND id=?", a.tenantID, agent).Take(&current).Error != nil || !current.Config.EntryEnabled() || !store.ExternalChoiceAllowed(ctx, a.tenantID, agent, current.Config.Collaboration) {
		return oi.ErrRelayDenied
	}
	permit, strategy, err := store.ExpertRestrictions(ctx, a.tenantID, agent, scope)
	if err != nil || strategy == "local_only" || !permit(target) {
		return oi.ErrRelayDenied
	}
	allowed, err := store.RelayBindings(ctx, a.tenantID, scope, role)
	t, ok := allowed[target]
	if err != nil || !ok || t.GroupID == origin || !t.Enabled || t.Revision != revision {
		return oi.ErrRelayDenied
	}
	token, uid, err := store.RelaySender(ctx, t)
	if err != nil {
		return oi.ErrRelayDenied
	}
	sender, err := NewAdapter(token, uid)
	if err != nil {
		return oi.ErrRelayDenied
	}
	sender.api.base, sender.api.http = a.api.base, a.api.http
	audience, err := sender.PreflightRelay(ctx, uid, t.GroupID, t.BotUID)
	if err != nil {
		return oi.ErrRelayDenied
	}
	return store.CheckRelayGrant(ctx, t, audience.AudienceDigest)
}
