package middleware

import (
	"context"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/common/redislock"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
)

const embedTurnKey = "embed-chat-turn"

// The request owns admission until setup succeeds. Only the synchronous
// HTTP handler accesses adopted. Detached QA receives a release function,
// never the reusable Gin context.
type embedTurn struct {
	owner   context.Context
	release func()
	adopted bool
}

func acquireEmbedTurn(ctx context.Context, active *sync.Map, client *redis.Client, key string) (*embedTurn, error) {
	if client == nil {
		if _, busy := active.LoadOrStore(key, struct{}{}); busy {
			return nil, redislock.ErrLockBusy
		}
		return &embedTurn{owner: context.Background(), release: func() { active.Delete(key) }}, nil
	}

	// Keep renewal alive even after the SSE client disconnects. OwnershipContext
	// is cancelled only on lost ownership or when the callback returns.
	acquired := make(chan context.Context)
	done := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		result <- redislock.TryWithRenewableLock(ctx, client, key, time.Minute, 20*time.Second, func(locked context.Context) error {
			acquired <- redislock.OwnershipContext(locked)
			<-done
			return nil
		})
	}()
	select {
	case err := <-result:
		return nil, err
	case owner := <-acquired:
		return &embedTurn{owner: owner, release: func() { close(done); <-result }}, nil
	}
}

func (t *embedTurn) serve(c *gin.Context) {
	c.Set(embedTurnKey, t)
	defer func() {
		if !t.adopted {
			t.release()
		}
	}()
	c.Next()
}

// AdoptEmbedTurn transfers an admitted request to a detached QA run.
// Lease loss must cancel the model even if the HTTP transport has gone away.
func AdoptEmbedTurn(c *gin.Context, cancel context.CancelFunc) func() {
	if c == nil {
		return nil
	}
	v, _ := c.Get(embedTurnKey)
	t, _ := v.(*embedTurn)
	if t == nil || t.adopted {
		return nil
	}
	t.adopted = true
	stop := context.AfterFunc(t.owner, cancel)
	if t.owner.Err() != nil {
		cancel()
	}
	return sync.OnceFunc(func() { stop(); t.release() })
}
