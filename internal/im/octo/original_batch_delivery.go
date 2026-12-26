package octo

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
)

func (a *Adapter) authorizeBatch(ctx context.Context, b *batchTransfer) error {
	if ctx.Err() != nil || !b.active(ctx, a.db) {
		return errBatchUnavailable
	}
	source, err := a.AuthorizeExecution(ctx, nil, b.source)
	if err != nil || source == nil || !source.AllowOriginalDelivery || source.OpenOriginals == "" || !slices.Contains(source.KnowledgeBaseIDs, b.list.KB) {
		return errBatchUnavailable
	}
	dest := source
	if b.target.ChatType != b.source.ChatType || b.target.ChatID != b.source.ChatID || b.target.UserID != b.source.UserID {
		dest, err = a.AuthorizeExecution(ctx, nil, b.target)
	}
	if err != nil || dest == nil || !dest.AllowOriginalDelivery || dest.OpenOriginals != source.OpenOriginals || source.AccountID != dest.AccountID || !slices.Contains(dest.KnowledgeBaseIDs, b.list.KB) {
		return errBatchUnavailable
	}
	if b.label != "" && a.recipientUID(ctx, b.source, b.label) != b.target.UserID {
		return errBatchUnavailable
	}
	if b.list.Audience != a.batchAudienceHash(b.source, b.target, dest) {
		return errBatchUnavailable
	}
	store := octointegration.NewStore(a.db)
	if !b.explicitKB && !store.UniqueBatchFolder(ctx, a.tenantID, source.KnowledgeBaseIDs, b.list.KB, b.list.Folder) {
		return errBatchUnavailable
	}
	refs := make([]types.OriginalBatchEntry, 0, len(b.list.Items))
	for _, item := range b.list.Items {
		refs = append(refs, b.sources[item.KnowledgeID])
	}
	return store.CheckOriginalBatch(ctx, a.tenantID, source.OpenOriginals, b.list.KB, refs)
}

func (b *batchTransfer) physical() []batchEntry {
	var results []batchEntry
	seen := map[string]bool{}
	for _, item := range b.list.Items {
		if !seen[item.SHA256] {
			results = append(results, item)
			seen[item.SHA256] = true
		}
	}
	return results
}

func (b *batchTransfer) write(ctx context.Context, item batchEntry, w io.Writer) error {
	src := b.sources[item.KnowledgeID]
	ref, err := types.ResolveKnowledgeOriginal(ctx, src.Handle, w)
	if err != nil || ref != src.Ref || ref.SHA256 != item.SHA256 || ref.Size != item.Size {
		return errBatchUnavailable
	}
	return nil
}

func (b *batchTransfer) archive(ctx context.Context, objects []batchEntry) ([]byte, error) {
	// Store already-compressed originals directly, bounded by the native
	// attachment capacity even if archive headers exceed the estimate.
	budget := int64(maxGeneratedFileBytes - len(b.row.Manifest))
	for _, entry := range objects {
		if entry.Size > budget {
			return nil, io.ErrShortBuffer
		}
		budget -= entry.Size
	}
	var stage originalStage
	z := zip.NewWriter(&stage)
	add := func(name string) (io.Writer, error) {
		return z.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
	}
	index, err := add("manifest.json")
	if err != nil {
		return nil, err
	}
	if _, err = io.WriteString(index, b.row.Manifest); err != nil {
		return nil, err
	}
	for _, item := range objects {
		w, err := add(item.Path)
		if err != nil {
			return nil, err
		}
		if err = b.write(ctx, item, w); err != nil {
			return nil, err
		}
	}
	if err = z.Close(); err != nil {
		return nil, err
	}
	return stage.Bytes(), nil
}

func (a *Adapter) sendBatchObject(ctx context.Context, b *batchTransfer, key, name string, data []byte) error {
	ctx = withOctoTurnState(ctx, func(s *octoTurnState) {
		s.batchObject = key
		s.frozenOriginal = b.row.ManifestHash
		s.hasFrozenOriginal = true
	})
	return a.sendGeneratedFile(ctx, b.target, name, data, "", func() error { return a.authorizeBatch(ctx, b) })
}

func batchFailure(err error, summary string) octobusiness.SessionArtifactResult {
	var failure *fileFailure
	if errors.Is(err, errBatchUncertain) || (errors.As(err, &failure) && failure.DeliveryOutcome() == "unknown") {
		return octobusiness.SessionArtifactResult{Uncertain: true, Message: summary + "存在待核对的投递回执，已停止。请先核对平台收件记录，未自动重发。"}
	}
	return octobusiness.SessionArtifactResult{Message: summary + "本批未完整交付。请核对文件范围、版本和授权，检查附件限制。仅在确认允许部分交付时引用原始请求继续。"}
}

func (a *Adapter) deliverOriginalBatch(ctx context.Context, in *im.IncomingMessage, text string, selection types.OriginalBatch) octobusiness.SessionArtifactResult {
	live, err := octobusiness.WithKnowledgeOriginalAuthority(ctx)
	if err != nil || a.db == nil {
		return batchFailure(errBatchUnavailable, "")
	}
	b, err := a.newBatch(live, in, text, selection)
	if err != nil {
		return batchFailure(err, "")
	}
	if err = b.freeze(live, a.db); err != nil {
		return batchFailure(err, "")
	}
	if err = a.authorizeBatch(live, b); err != nil {
		return batchFailure(err, "")
	}
	objects := b.physical()
	summary := fmt.Sprintf("清单共 %d 份，缺口 %d 份，本批去重后 %d 个文件。", len(b.list.Items)+b.list.Omitted, b.list.Omitted, len(objects))
	if !b.list.Partial {
		key := b.key("archive")
		if !b.sent[key] {
			data, err := b.archive(live, objects)
			if errors.Is(err, io.ErrShortBuffer) {
				return octobusiness.SessionArtifactResult{Message: summary + "完整归档超出附件容量，未发送。可缩小范围或明确要求按类别逐件发送并允许部分交付。"}
			}
			if err != nil {
				return batchFailure(err, summary)
			}
			if err = a.sendBatchObject(live, b, key, "originals-"+b.row.ManifestHash[:12]+".zip", data); err != nil {
				return batchFailure(err, summary)
			}
		}
		return octobusiness.SessionArtifactResult{Accepted: true, Message: summary + "平台已接受附清单的完整归档，尚未确认下载。"}
	}
	confirmed, oversized := 0, 0
	for _, item := range objects {
		key := b.key(item.SHA256)
		if b.sent[key] {
			confirmed++
			continue
		}
		if item.Size > maxGeneratedFileBytes {
			oversized++
			continue
		}
		var stage originalStage
		err = b.write(live, item, &stage)
		if err == nil {
			err = a.sendBatchObject(live, b, key, strings.ReplaceAll(item.Path, "/", "-"), stage.Bytes())
		}
		if err != nil {
			return batchFailure(err, summary+fmt.Sprintf("已核对 %d 个成功回执，后续未确认。", confirmed))
		}
		confirmed++
	}
	summary += fmt.Sprintf("平台已接受 %d 个文件，尚未确认下载。", confirmed)
	if oversized != 0 {
		summary += fmt.Sprintf("%d 个超限未发送，请单独申请内部取件。", oversized)
	}
	return octobusiness.SessionArtifactResult{Accepted: b.list.Omitted == 0 && confirmed == len(objects), Message: summary}
}
