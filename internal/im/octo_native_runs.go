package im

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/redis/go-redis/v9"
)

// Never replace an earlier turn's target. The owner digest already binds the
// employee, exact room, session, role, agent version and live scope.
type nativeRun struct{ owner, id string }

func (r nativeRun) key() string                  { return "im:octo:runs:v1:" + r.owner }
func (r nativeRun) member(message string) string { return r.id + ":" + message }

func (s *Service) publishNativeRun(ctx context.Context, r nativeRun, message string) {
	if s.redis == nil {
		return
	}
	const ttl = inflightTTL
	_, err := s.redis.TxPipelined(ctx, func(p redis.Pipeliner) error {
		p.ZRemRangeByScore(ctx, r.key(), "-inf", fmt.Sprint(time.Now().Unix()))
		p.ZAdd(ctx, r.key(), redis.Z{Score: float64(time.Now().Add(ttl).Unix()), Member: r.member(message)})
		p.Expire(ctx, r.key(), ttl)
		return nil
	})
	if err == nil {
		keepMapping(ctx, s.redis, r.key(), r.member(message), true)
	}
}

type nativeCandidate struct {
	queued *qaRequest
	local  *inflightEntry
	remote string
}

const (
	noRun    = "没有找到可核实的当前任务。"
	manyRuns = "有多个任务或记录尚未同步，未停止任何任务。请发送 /tasks 后指定任务号。"
)

func (s *Service) nativeCandidates(ctx context.Context, b *octoExecutionBinding) (map[string]nativeCandidate, bool) {
	owner := b.ownerDigest()
	key := makeUserKey(b.channelID, b.msg.UserID, b.msg.ChatID, "")
	entries := map[string]nativeCandidate{}
	if s.redis != nil {
		rows, err := s.redis.ZRangeByScore(ctx, (nativeRun{owner: owner}).key(), &redis.ZRangeBy{Min: fmt.Sprint(time.Now().Unix() + 1), Max: "+inf", Count: 101}).Result()
		if err != nil || len(rows) > 100 {
			return nil, false
		}
		for _, row := range rows {
			id, target, ok := strings.Cut(row, ":")
			if !ok || !teamProgressID.MatchString(id) || target == "" || entries[id].remote != "" {
				return nil, false
			}
			entries[id] = nativeCandidate{remote: target}
		}
	}
	ok := true
	s.inflight.Range(func(k, v any) bool {
		run, native := k.(nativeRun)
		if !native || run.owner != owner {
			return true
		}
		item := entries[run.id]
		item.local = v.(*inflightEntry)
		if t := item.local.target.Load(); item.remote != "" && (t == nil || item.remote != t.assistantMessageID) {
			ok = false
			return false
		}
		entries[run.id] = item
		return true
	})
	if !ok {
		return nil, false
	}
	q := s.qaQueue
	q.mu.Lock()
	for _, req := range q.queue {
		if req.userKey != key || req.octoBinding == nil || req.octoBinding.ownerDigest() != owner {
			continue
		}
		id := req.octoBinding.teamID()
		if _, duplicate := entries[id]; duplicate {
			q.mu.Unlock()
			return nil, false
		}
		entries[id] = nativeCandidate{queued: req}
	}
	q.mu.Unlock()
	return entries, true
}

func (s *Service) ambiguousNativeRun(ctx context.Context, b *octoExecutionBinding, count int) bool {
	if s.redis == nil {
		return false
	}
	key := makeUserKey(b.channelID, b.msg.UserID, b.msg.ChatID, "")
	// Legacy writers expose only one pointer, even for multiple overlapping runs.
	// Never add it to a task list or treat it as unambiguous.
	n, err := s.redis.Exists(ctx, RedisKeyInflight+key).Result()
	if err != nil || n != 0 {
		return true
	}
	queued, err := s.redis.Get(ctx, RedisKeyQueueUser+key).Int()
	return (err != nil && err != redis.Nil) || queued > count
}

func (s *Service) nativeRunCommand(ctx context.Context, c octoTeamCommand, b *octoExecutionBinding, scope *ExecutionScope, policy OctoTeamPolicy, mapping *ChannelSession) string {
	entries, ok := s.nativeCandidates(ctx, b)
	if !ok {
		return "暂时无法核实任务记录，未执行操作。"
	}
	if c.action == teamList {
		var rows []string
		for id, item := range entries {
			label := "运行中"
			if item.queued != nil {
				label = "排队中"
			} else if item.local == nil {
				label = "其他实例运行记录"
			}
			rows = append(rows, id+" · "+label)
		}
		if len(rows) == 0 {
			return "当前会话未找到本人正在执行的任务。"
		}
		slices.Sort(rows)
		return "本会话中我发起的问答与协作任务\n" + strings.Join(rows, "\n") + "\n查看 /status 任务号，停止 /stop 任务号"
	}
	if c.id == "" {
		if len(entries) > 1 || s.ambiguousNativeRun(ctx, b, len(entries)) {
			return manyRuns
		}
		if len(entries) == 0 {
			return noRun
		}
		for id := range entries {
			c.id = id
		}
	}
	if t := s.activeOctoTeam(c.id, b); t != nil {
		if c.action != teamStop && policy.Mode == types.CollaborationModeOff {
			return teamUnavailable
		}
		return t.controlTurn(ctx, c, b, scope, policy)
	}
	item, found := entries[c.id]
	if !found {
		if receipt, ok := b.recentTeam(mapping, c.id); ok && c.action == teamDetails && policy.Mode != types.CollaborationModeOff {
			text, _ := receipt.continueTurn(ctx, c, b, policy)
			return text
		}
		return teamUnavailable
	}
	if item.queued != nil {
		q := s.qaQueue
		q.mu.Lock()
		defer q.mu.Unlock()
		if c.action == teamDetails {
			return "当前任务正在排队。"
		}
		if q.removeMatchingLocked(item.queued.userKey, item.queued) {
			return "已取消排队中的任务。"
		}
		return noRun
	}
	if item.local != nil {
		if c.action == teamDetails {
			return "当前任务正在执行。"
		}
		if live, _ := s.inflight.Load(nativeRun{owner: b.ownerDigest(), id: c.id}); live != item.local {
			return noRun
		}
		item.local.cancel()
		return "已请求中止当前回答。已发出的消息无法撤回。"
	}
	if c.action == teamDetails {
		return "已找到运行中的任务记录，等待处理结果。"
	}
	if err := s.writeStopEvent(ctx, b.sessionID, item.remote); err != nil {
		return "无法确认停止请求已提交，请核实任务状态。"
	}
	return "已提交停止请求，等待执行端确认。"
}
