package octo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	"github.com/Tencent/WeKnora/internal/types"
)

var (
	errBatchUnavailable = errors.New("original batch unavailable")
	errBatchUncertain   = errors.New("unconfirmed original batch receipt")
)

type batchOrder struct {
	target          originalOrder
	resume, partial bool
	kb              string
}

// This only validates the native instruction after the entry model chose
// deliver_artifact. A model-supplied mode, subset or address cannot grant it.
func parseBatchOrder(text string, b types.OriginalBatch, dm bool) (batchOrder, bool) {
	var order batchOrder
	text = strings.TrimSpace(strings.TrimRight(strings.TrimSpace(text), "。！!"))
	if strings.ContainsAny(text, "\r\n") {
		return order, false
	}
	text = strings.TrimPrefix(text, "请")
	text = strings.TrimPrefix(text, "帮我")
	if strings.HasPrefix(text, "继续") {
		order.resume = true
		text = strings.TrimPrefix(text, "继续")
	}
	text, ok := strings.CutPrefix(text, "把")
	if !ok {
		return order, false
	}
	text = strings.TrimSpace(text)
	if strings.HasPrefix(text, "["+b.KnowledgeBaseID+"] ") {
		order.kb = b.KnowledgeBaseID
		text = strings.TrimPrefix(text, "["+b.KnowledgeBaseID+"] ")
	}
	folder, tail, ok := strings.Cut(text, "目录的所有原件按类别")
	if !ok || strings.TrimSpace(folder) != b.Folder || b.Folder == "" || strings.ContainsAny(folder, "，。；!?！？,;@[]") {
		return order, false
	}
	switch {
	case strings.HasPrefix(tail, "逐件") && strings.HasSuffix(tail, "，允许部分交付"):
		order.partial = true
		tail = strings.TrimSuffix(strings.TrimPrefix(tail, "逐件"), "，允许部分交付")
	case strings.HasPrefix(tail, "打包"):
		tail = strings.TrimPrefix(tail, "打包")
	default:
		return order, false
	}
	order.target, ok = parseOriginalOrder("batch "+tail, "batch", dm)
	return order, ok
}

type batchEntry struct {
	Category    string `json:"category"`
	Folder      string `json:"folder"`
	KnowledgeID string `json:"knowledge_id"`
	Version     string `json:"version"`
	Name        string `json:"name"`
	Path        string `json:"path"`
	SHA256      string `json:"sha256"`
	Size        int64  `json:"size"`
	Source      string `json:"source"`
}

type batchManifest struct {
	KB       string       `json:"knowledge_base_id"`
	Folder   string       `json:"folder"`
	Audience string       `json:"audience"`
	Partial  bool         `json:"partial"`
	Items    []batchEntry `json:"items"`
	Omitted  int          `json:"omitted"`
}

type batchRow struct {
	TenantID                                                   uint64
	ChannelID, SourceMessageID, RootMessageID, ActiveMessageID string
	ManifestHash, Manifest                                     string
	CreatedAt                                                  time.Time
}

func (batchRow) TableName() string { return "octo_original_batches" }

type batchTransfer struct {
	row            batchRow
	list           batchManifest
	sources        map[string]types.OriginalBatchEntry
	source, target *im.IncomingMessage
	explicitKB     bool
	label          string
	sent           map[string]bool
}

func batchDigest(v any) string {
	b, _ := json.Marshal(v)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func batchAudience(scope *im.ExecutionScope, target *im.IncomingMessage) string {
	if target.ChatType == im.ChatTypeDirect {
		return target.UserID
	}
	ids := slices.Clone(scope.OriginalAudience)
	slices.Sort(ids)
	return batchDigest(ids)
}

func batchLabel(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || strings.ContainsRune("\\/:*?\"<>|", r) {
			return '_'
		}
		return r
	}, s)
	s = strings.Trim(s, " .")
	if s == "" {
		return "files"
	}
	chars := []rune(s)
	label := strings.Trim(string(chars[:min(len(chars), 40)]), " .")
	stem, _, _ := strings.Cut(label, ".")
	stem = strings.ToUpper(strings.TrimSpace(stem))
	switch stem {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$", "CLOCK$":
		return "_" + label
	}
	for _, prefix := range []string{"COM", "LPT"} {
		suffix, found := strings.CutPrefix(stem, prefix)
		if found && len([]rune(suffix)) == 1 && strings.Contains("0123456789¹²³", suffix) {
			return "_" + label
		}
	}
	return label
}

// Assign each digest one ordinal but derive the visible path only from a
// retained authorized source. Paths are presentation, not receipt identities.
func batchDisplayPath(category, name, version string, ordinal int) (string, error) {
	if version != "" {
		name = batchLabel(version) + "-" + name
	}
	label := fmt.Sprintf("%03d-%s", ordinal, name)
	if !validGeneratedFilename(batchLabel(category)+"-"+label) || len(batchLabel(category))+1+len(label) > 240 {
		return "", errBatchUnavailable
	}
	return path.Join(batchLabel(category), label), nil
}

func makeBatchEntries(selection types.OriginalBatch) ([]batchEntry, map[string]types.OriginalBatchEntry, error) {
	sources := map[string]types.OriginalBatchEntry{}
	items := make([]batchEntry, 0, len(selection.Entries))
	paths := map[string]string{}
	slices.SortFunc(selection.Entries, func(a, b types.OriginalBatchEntry) int {
		if a.Folder == b.Folder {
			return strings.Compare(a.Ref.KnowledgeID, b.Ref.KnowledgeID)
		}
		return strings.Compare(a.Folder, b.Folder)
	})
	for _, entry := range selection.Entries {
		ref := entry.Ref
		if ref.Size <= 0 || ref.Kind != "original" || ref.SHA256 != ref.SourceSHA256 || ref.KnowledgeBaseID != selection.KnowledgeBaseID || ref.SHA256 == "" || sources[ref.KnowledgeID].Handle != "" {
			return nil, nil, errBatchUnavailable
		}
		category := "files"
		if entry.Folder != selection.Folder {
			relative, ok := strings.CutPrefix(entry.Folder, selection.Folder+"/")
			if !ok {
				return nil, nil, errBatchUnavailable
			}
			category, _, _ = strings.Cut(relative, "/")
		}
		if paths[ref.SHA256] == "" {
			visible, err := batchDisplayPath(category, ref.Name, ref.Version, len(paths)+1)
			if err != nil {
				return nil, nil, err
			}
			paths[ref.SHA256] = visible
		}
		source := batchDigest([]string{ref.ResourceID, ref.SourceRevision})
		items = append(items, batchEntry{category, entry.Folder, ref.KnowledgeID, ref.Version, ref.Name, paths[ref.SHA256], ref.SHA256, ref.Size, source})
		sources[ref.KnowledgeID] = entry
	}
	return items, sources, nil
}

func (a *Adapter) batchAudienceHash(in, target *im.IncomingMessage, dest *im.ExecutionScope) string {
	return batchDigest([]string{a.uid, dest.AccountID, in.UserID, in.ChatID, in.Extra["octo_channel_type"], target.Extra["octo_channel_id"], target.Extra["octo_channel_type"], batchAudience(dest, target)})
}

func (a *Adapter) newBatch(ctx context.Context, in *im.IncomingMessage, text string, selection types.OriginalBatch) (*batchTransfer, error) {
	order, ok := parseBatchOrder(text, selection, in.ChatType == im.ChatTypeDirect)
	if !ok || (!order.partial && len(selection.Omitted) != 0) {
		return nil, errBatchUnavailable
	}
	root := in.MessageID
	if order.resume {
		if in.Quote == nil || in.Quote.SenderID != in.UserID || !wire.DecimalID(in.Quote.MessageID) {
			return nil, errBatchUnavailable
		}
		root = "octo:" + a.uid + ":" + in.Quote.MessageID
		if root == in.MessageID {
			return nil, errBatchUnavailable
		}
	} else if in.Quote != nil {
		return nil, errBatchUnavailable
	}
	target, err := a.originalTarget(ctx, in, order.target)
	if err != nil {
		return nil, err
	}
	dest, err := a.AuthorizeExecution(ctx, nil, target)
	if err != nil || dest == nil || !dest.AllowOriginalDelivery {
		return nil, errBatchUnavailable
	}
	audience := a.batchAudienceHash(in, target, dest)
	entries, sources, err := makeBatchEntries(selection)
	if err != nil || len(entries) == 0 {
		return nil, errBatchUnavailable
	}
	transfer := &batchTransfer{
		row:     batchRow{TenantID: a.tenantID, ChannelID: a.channelID, SourceMessageID: in.MessageID, RootMessageID: root, ActiveMessageID: in.MessageID, CreatedAt: time.Now().UTC()},
		list:    batchManifest{selection.KnowledgeBaseID, selection.Folder, audience, order.partial, entries, len(selection.Omitted)},
		sources: sources, source: in, target: target, label: order.target.label, explicitKB: order.kb != "", sent: map[string]bool{},
	}
	return transfer, nil
}
