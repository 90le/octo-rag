package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/common/redislock"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestEmbedTurnOutlivesHTTPUntilQAEnds(t *testing.T) {
	for _, backend := range []string{"local", "redis"} {
		t.Run(backend, func(t *testing.T) {
			var active sync.Map
			var client *redis.Client
			if backend == "redis" {
				mini := miniredis.RunT(t)
				client = redis.NewClient(&redis.Options{Addr: mini.Addr()})
				t.Cleanup(func() { _ = client.Close() })
			}
			router := gin.New()
			var finish func()
			qa, cancel := context.WithCancel(context.Background())
			defer cancel()
			router.POST("/", func(c *gin.Context) {
				turn, err := acquireEmbedTurn(c.Request.Context(), &active, client, "turn")
				if err != nil {
					require.ErrorIs(t, err, redislock.ErrLockBusy)
					c.AbortWithStatus(http.StatusTooManyRequests)
					return
				}
				turn.serve(c)
			}, func(c *gin.Context) {
				if c.Query("start") == "" {
					c.AbortWithStatus(http.StatusBadRequest)
					return
				}
				finish = AdoptEmbedTurn(c, cancel)
				require.NotNil(t, finish)
				c.Status(http.StatusOK)
			})
			send := func(path string) int {
				ctx, disconnect := context.WithCancel(context.Background())
				defer disconnect()
				w := httptest.NewRecorder()
				router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, nil).WithContext(ctx))
				return w.Code
			}
			require.Equal(t, http.StatusBadRequest, send("/"))
			require.Equal(t, http.StatusOK, send("/?start=1"))
			require.Equal(t, http.StatusTooManyRequests, send("/?start=1"))
			require.NoError(t, qa.Err())
			finish()
			finish()
			require.Equal(t, http.StatusOK, send("/?start=1"))
			finish()
		})
	}
}

func TestEmbedTurnLossCancelsDetachedQA(t *testing.T) {
	owner, lose := context.WithCancel(context.Background())
	defer lose()
	qa, cancel := context.WithCancel(context.Background())
	defer cancel()
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Set(embedTurnKey, &embedTurn{owner: owner, release: func() {}})
	finish := AdoptEmbedTurn(c, cancel)
	require.NotNil(t, finish)
	defer finish()
	lose()
	select {
	case <-qa.Done():
	case <-time.After(time.Second):
		t.Fatal("lost lease did not cancel model")
	}
}
