package router

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/hibiken/asynq"
)

type liteTaskInspector struct {
	noopTaskInspector // Redis queue statistics and server heartbeats remain unavailable.
	exec              *SyncTaskExecutor
}

// NewLiteTaskInspector exposes in-memory task liveness and cancellation to housekeeping.
func NewLiteTaskInspector(exec *SyncTaskExecutor) interfaces.TaskInspector {
	if exec == nil {
		return noopTaskInspector{}
	}
	return &liteTaskInspector{exec: exec}
}

// NewLiteSyncTaskProbeForExecutor lets stale-sync recovery check the live Lite executor.
func NewLiteSyncTaskProbeForExecutor(exec *SyncTaskExecutor) interfaces.SyncTaskProbe {
	if exec == nil {
		return noopTaskInspector{}
	}
	return &liteTaskInspector{exec: exec}
}

func (i *liteTaskInspector) hasTask(
	ctx context.Context, id string, matches func(string, []byte, string) bool,
) (bool, error) {
	if id == "" {
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	found := false
	i.exec.visitLiveTasks(func(task *asynq.Task) bool {
		found = matches(task.Type(), task.Payload(), id)
		return found || ctx.Err() != nil
	})
	return found, ctx.Err()
}

// HasLiveSyncTask checks all pools for sync work belonging to the data source.
func (i *liteTaskInspector) HasLiveSyncTask(ctx context.Context, dataSourceID string) (bool, error) {
	return i.hasTask(ctx, dataSourceID, func(typ string, payload []byte, id string) bool {
		var probe runtimeTaskPayloadProbe
		return typ == types.TypeDataSourceSync && json.Unmarshal(payload, &probe) == nil && probe.DataSourceID == id
	})
}

// HasQueuedTasksForKnowledge includes active and scheduled document processing.
func (i *liteTaskInspector) HasQueuedTasksForKnowledge(ctx context.Context, knowledgeID string) (bool, error) {
	return i.hasTask(ctx, knowledgeID, matchesKnowledge)
}

// HasQueuedDeleteTasksForKnowledge checks batch deletions separately from parsing.
func (i *liteTaskInspector) HasQueuedDeleteTasksForKnowledge(ctx context.Context, knowledgeID string) (bool, error) {
	return i.hasTask(ctx, knowledgeID, matchesKnowledgeListDelete)
}

// QueuedKnowledgeIDs returns parse work even if a deletion payload is malformed.
func (i *liteTaskInspector) QueuedKnowledgeIDs(ctx context.Context) (map[string]struct{}, error) {
	work, _, err := i.QueuedKnowledgeTasks(ctx)
	if work != nil {
		return work, nil
	}
	return nil, err
}

// QueuedKnowledgeTasks collects processing and deletion IDs in a single walk.
func (i *liteTaskInspector) QueuedKnowledgeTasks(
	ctx context.Context,
) (map[string]struct{}, map[string]struct{}, error) {
	work, deletes := make(map[string]struct{}), make(map[string]struct{})
	var deleteErr error
	i.exec.visitLiveTasks(func(task *asynq.Task) bool {
		if ctx.Err() != nil {
			return true
		}
		if task.Type() == types.TypeKnowledgeListDelete {
			var batch struct {
				IDs []string `json:"knowledge_ids"`
			}
			if err := json.Unmarshal(task.Payload(), &batch); err != nil {
				deleteErr = fmt.Errorf("decode queued knowledge deletion: %w", err)
				return false
			}
			for _, id := range batch.IDs {
				if id != "" {
					deletes[id] = struct{}{}
				}
			}
		} else if _, ok := taskTypesForKnowledgeCancel[task.Type()]; ok {
			var probe knowledgeIDProbe
			if json.Unmarshal(task.Payload(), &probe) == nil && probe.KnowledgeID != "" {
				work[probe.KnowledgeID] = struct{}{}
			}
		}
		return false
	})
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	return work, deletes, deleteErr
}

// CancelTasksForKnowledge removes waiting work and signals matching active handlers.
func (i *liteTaskInspector) CancelTasksForKnowledge(ctx context.Context, knowledgeID string) (int, int, error) {
	return i.CancelTasksForKnowledgeBeforeAttempt(ctx, knowledgeID, 0, 0)
}

// CancelTasksForKnowledgeBeforeAttempt removes waiting work and signals matching
// active handlers while sparing tasks belonging to attempt >= beforeAttempt or
// a newer manual document version > maxManualVersion.
func (i *liteTaskInspector) CancelTasksForKnowledgeBeforeAttempt(ctx context.Context, knowledgeID string, beforeAttempt, maxManualVersion int) (int, int, error) {
	if knowledgeID == "" || ctx.Err() != nil {
		return 0, 0, ctx.Err()
	}
	deleted, cancelled := i.exec.cancelMatchingTasks(func(typ string, payload []byte) bool {
		return matchesKnowledgeBeforeAttempt(typ, payload, knowledgeID, beforeAttempt, maxManualVersion)
	})
	return deleted, cancelled, nil
}

// CancelTasksForKnowledgeBase preserves durable KB and index cleanup tasks.
func (i *liteTaskInspector) CancelTasksForKnowledgeBase(
	ctx context.Context, knowledgeBaseID string, knowledgeIDs, dataSourceIDs []string,
) (int, int, error) {
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}
	idSet := func(ids []string) map[string]struct{} {
		set := make(map[string]struct{}, len(ids))
		for _, id := range ids {
			if id != "" {
				set[id] = struct{}{}
			}
		}
		return set
	}
	docs, sources := idSet(knowledgeIDs), idSet(dataSourceIDs)
	if knowledgeBaseID == "" && len(docs) == 0 && len(sources) == 0 {
		return 0, 0, nil
	}
	deleted, cancelled := i.exec.cancelMatchingTasks(func(typ string, payload []byte) bool {
		return matchesKnowledgeBase(typ, payload, knowledgeBaseID, docs, sources)
	})
	return deleted, cancelled, nil
}
