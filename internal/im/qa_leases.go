package im

import (
	"context"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

const inflightTTL = 10 * time.Minute

// Renew only a still-published target. A late tick cannot resurrect a finished
// turn or keep its successor alive. Keep the wire format readable by old nodes.
var renewMapping = redis.NewScript(`
if ARGV[2] == "native" then
  if not redis.call("ZSCORE", KEYS[1], ARGV[1]) then return 0 end
  redis.call("ZADD", KEYS[1], ARGV[3], ARGV[1])
elseif redis.call("GET", KEYS[1]) ~= ARGV[1] then
  return 0
end
return redis.call("PEXPIRE", KEYS[1], ARGV[4])
`)

func keepMapping(ctx context.Context, client *redis.Client, key, value string, native bool) {
	mode := "plain"
	if native {
		mode = "native"
	}
	go func() {
		ticker := time.NewTicker(inflightTTL / 3)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				call, cancel := context.WithTimeout(ctx, 5*time.Second)
				ok, err := renewMapping.Run(call, client, []string{key}, value, mode, time.Now().Add(inflightTTL).Unix(), inflightTTL.Milliseconds()).Int()
				cancel()
				if err == nil && ok == 0 {
					return
				}
			}
		}
	}()
}

// The integer key remains compatible with legacy INCR/DECR writers. Only
// slots with a matching owner in the companion set may be reclaimed. A
// rejected waiter must never extend either key's crash recovery deadline.
var slotScript = redis.NewScript(`
local key, owners = KEYS[1], KEYS[2]
local op, owner = ARGV[1], ARGV[2]
local ttl = tonumber(ARGV[3])
local clock = redis.call("TIME")
local now = tonumber(clock[1])*1000 + math.floor(tonumber(clock[2])/1000)
local count = tonumber(redis.call("GET", key) or "0")
if redis.call("EXISTS", key) == 0 then redis.call("DEL", owners) end
local expired = redis.call("ZREMRANGEBYSCORE",owners,"-inf",now)
if expired > 0 then
  redis.call("DECRBY", key, math.min(expired, math.max(count,0)))
  count = count - expired
end
if op == "release" then
  if redis.call("ZREM",owners,owner)==1 and count>0 then redis.call("DECR",key) end
  return 1
end
if not redis.call("ZSCORE",owners,owner) then
  if op ~= "acquire" or count >= tonumber(ARGV[4]) then return 0 end
  count = math.max(0,count,redis.call("ZCARD",owners))+1
  redis.call("SET",key,count)
end
redis.call("ZADD", owners, now+ttl,owner)
redis.call("PEXPIRE", owners, ttl)
redis.call("PEXPIRE", key, ttl)
return 1
`)

type queueSlot struct {
	client     *redis.Client
	key, owner string
	ttl        time.Duration
}

func (l queueSlot) update(ctx context.Context, action string, limit int) (bool, error) {
	result, err := slotScript.Run(ctx, l.client, []string{l.key, "im:leases:v1:" + l.key}, action, l.owner, l.ttl.Milliseconds(), limit).Int()
	return result == 1, err
}

func reserveSlot(ctx context.Context, client *redis.Client, key string, limit int, ttl time.Duration, onLoss context.CancelFunc) (func(), error) {
	l := queueSlot{client: client, key: key, owner: uuid.NewString(), ttl: ttl}
	if ok, err := l.update(ctx, "acquire", limit); !ok || err != nil {
		return nil, err
	}
	// A cancelled handler may still be draining. Hold its slot until the
	// worker actually returns. Loss of a confirmed lease cancels its work.
	stop := make(chan struct{})
	go func() {
		ticker := time.NewTicker(ttl / 3)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				call, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				ok, err := l.update(call, "renew", limit)
				cancel()
				if err != nil || !ok {
					if onLoss != nil {
						onLoss()
					}
					return
				}
			}
		}
	}()
	return sync.OnceFunc(func() {
		close(stop)
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = l.update(cleanup, "release", limit)
	}), nil
}
