package service

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/hibiken/asynq"
	"github.com/redis/go-redis/v9"
)

// liteMultimodalPending stands in for the Redis multimodal:pending:<kid>
// counter in Lite mode. Lite runs every task inside this process, so an
// in-memory counter sees every image; without one, each finished image
// enqueued post-process, and the first one sealed the enrichment fan-out
// before the other images had written their OCR / caption chunks. The
// counter is lost on restart, where the Lite startup reset already fails
// rows that were still processing.
//
// Legacy tasks without a batch retain the missing-key fallback. A task carrying
// a batch may change the counter only while that batch still owns it.
type liteMultimodalGenerationEntry struct {
	generation int64
	expiresAt  time.Time
}

const liteMultimodalGenerationTTL = 24 * time.Hour

var liteMultimodalPending = struct {
	sync.Mutex
	counts      map[string]int64
	batches     map[string]string
	generations map[string]liteMultimodalGenerationEntry
}{
	counts:      map[string]int64{},
	batches:     map[string]string{},
	generations: map[string]liteMultimodalGenerationEntry{},
}

func pruneExpiredLiteMultimodalGenerationsLocked(now time.Time) {
	for k, entry := range liteMultimodalPending.generations {
		if !entry.expiresAt.After(now) {
			delete(liteMultimodalPending.generations, k)
		}
	}
}

func liteMultimodalSet(key string, n int64) {
	liteMultimodalPending.Lock()
	defer liteMultimodalPending.Unlock()
	liteMultimodalPending.counts[key] = n
	delete(liteMultimodalPending.batches, key)
}

func liteMultimodalDel(key string) {
	liteMultimodalPending.Lock()
	defer liteMultimodalPending.Unlock()
	delete(liteMultimodalPending.counts, key)
	delete(liteMultimodalPending.batches, key)
	delete(liteMultimodalPending.generations, key)
}

// Check ownership in the same operation as the mutation: a reparse can seed
// its counter while an older image worker or fan-out is still finishing.
var decrementMultimodalCounterScript = redis.NewScript(`
if (redis.call('GET', KEYS[2]) or '') ~= ARGV[1] then
    return {0, 0}
end
return {1, redis.call('DECRBY', KEYS[1], ARGV[2])}
`)

var deleteMultimodalCounterScript = redis.NewScript(`
if (redis.call('GET', KEYS[2]) or '') ~= ARGV[1] then
    return 0
end
return redis.call('DEL', KEYS[1], KEYS[2])
`)

// The generation outlives its count and batch. A delayed publisher must
// not reseed even after the last worker of a newer generation has finished.
var seedMultimodalCounterForGenerationScript = redis.NewScript(`
local cur = tonumber(redis.call('GET', KEYS[3]) or '0')
local nextGen = tonumber(ARGV[3])
if nextGen > 0 and cur > nextGen then
    return 0
end
redis.call('SET', KEYS[1], ARGV[1], 'EX', 86400)
redis.call('SET', KEYS[2], ARGV[2], 'EX', 86400)
if nextGen > 0 then
    redis.call('SET', KEYS[3], ARGV[3], 'EX', 86400)
end
return 1
`)

func seedMultimodalCounterForGeneration(ctx context.Context, client *redis.Client, key, batch string, count, generation int64) (bool, error) {
	if generation <= 0 {
		return true, seedMultimodalCounter(ctx, client, key, batch, count)
	}
	if client != nil {
		seeded, err := seedMultimodalCounterForGenerationScript.Run(ctx, client, []string{key, key + ":batch", key + ":gen"}, count, batch, generation).Int64()
		return seeded == 1, err
	}
	liteMultimodalPending.Lock()
	defer liteMultimodalPending.Unlock()
	now := time.Now()
	pruneExpiredLiteMultimodalGenerationsLocked(now)
	if entry, ok := liteMultimodalPending.generations[key]; ok && entry.generation > generation {
		return false, nil
	}
	liteMultimodalPending.generations[key] = liteMultimodalGenerationEntry{
		generation: generation,
		expiresAt:  now.Add(liteMultimodalGenerationTTL),
	}
	liteMultimodalPending.counts[key] = count
	liteMultimodalPending.batches[key] = batch
	return true, nil
}

func seedMultimodalCounter(ctx context.Context, client *redis.Client, key, batch string, count int64) error {
	if client != nil {
		_, err := client.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
			pipe.Set(ctx, key, count, 24*time.Hour)
			pipe.Set(ctx, key+":batch", batch, 24*time.Hour)
			return nil
		})
		return err
	}
	liteMultimodalPending.Lock()
	defer liteMultimodalPending.Unlock()
	liteMultimodalPending.counts[key] = count
	liteMultimodalPending.batches[key] = batch
	return nil
}

func decrementMultimodalCounter(
	ctx context.Context, client *redis.Client, key, batch string, by int64,
) (int64, bool, error) {
	if client != nil {
		result, err := decrementMultimodalCounterScript.Run(ctx, client, []string{key, key + ":batch"}, batch, by).
			Int64Slice()
		if err != nil {
			return 0, false, err
		}
		return result[1], result[0] == 1, nil
	}
	liteMultimodalPending.Lock()
	defer liteMultimodalPending.Unlock()
	if liteMultimodalPending.batches[key] != batch {
		return 0, false, nil
	}
	pending := liteMultimodalPending.counts[key] - by
	liteMultimodalPending.counts[key] = pending
	return pending, true, nil
}

func deleteMultimodalCounter(ctx context.Context, client *redis.Client, key, batch string) {
	if client != nil {
		deleteMultimodalCounterScript.Run(ctx, client, []string{key, key + ":batch"}, batch)
		return
	}
	liteMultimodalPending.Lock()
	defer liteMultimodalPending.Unlock()
	if liteMultimodalPending.batches[key] == batch {
		delete(liteMultimodalPending.counts, key)
		delete(liteMultimodalPending.batches, key)
	}
}

// postProcessEnqueueAttempts bounds the in-place retry of the post-process
// enqueue. That enqueue is the only thing that moves a knowledge out of
// "processing" once its images are counted; retrying the whole image task
// instead would run the VLM again and write its chunks twice.
const (
	postProcessEnqueueAttempts = 3
	postProcessEnqueueBackoff  = 500 * time.Millisecond
)

// enqueueWithRetry enqueues task, retrying transient failures with a short
// linear backoff. It stops early when ctx is done.
func enqueueWithRetry(ctx context.Context, enq interfaces.TaskEnqueuer, task *asynq.Task) error {
	var lastErr error
	for attempt := 1; attempt <= postProcessEnqueueAttempts; attempt++ {
		_, err := enq.Enqueue(task)
		if err == nil {
			return nil
		}
		lastErr = err
		if attempt == postProcessEnqueueAttempts {
			break
		}
		select {
		case <-time.After(time.Duration(attempt) * postProcessEnqueueBackoff):
		case <-ctx.Done():
			return fmt.Errorf("enqueue %s: %w (last error: %v)", task.Type(), ctx.Err(), lastErr)
		}
	}
	return fmt.Errorf("enqueue %s after %d attempts: %w", task.Type(), postProcessEnqueueAttempts, lastErr)
}
