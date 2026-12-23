package repositories

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/NdoleStudio/httpsms/pkg/telemetry"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"
)

func newTestUserLookupCache(t *testing.T) *UserLookupCache {
	t.Helper()
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr(), MaxRetries: -1})
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	duration, err := noop.NewMeterProvider().Meter("test").Float64Histogram("cache.redis.lookup.duration")
	require.NoError(t, err)
	logger := &messageThreadTestLogger{}
	return NewUserLookupCache(logger, telemetry.NewOtelLogger("test", logger), client, duration)
}

type userLookupTestResult struct {
	user *entities.User
	err  error
}

type userLookupWaitContext struct {
	context.Context
	waiting chan struct{}
	once    sync.Once
}

func (ctx *userLookupWaitContext) Done() <-chan struct{} {
	ctx.once.Do(func() { close(ctx.waiting) })
	return ctx.Context.Done()
}

func awaitUserLookupTestResult(t *testing.T, result <-chan userLookupTestResult) userLookupTestResult {
	t.Helper()
	select {
	case value := <-result:
		return value
	case <-time.After(time.Second):
		t.Fatal("lookup did not return while another caller was blocked")
		return userLookupTestResult{}
	}
}

func TestUserLookupCacheSeparatesCallerCancellation(t *testing.T) {
	for _, cancelled := range []string{"leader", "follower"} {
		t.Run(cancelled, func(t *testing.T) {
			cache := newTestUserLookupCache(t)
			started, release := make(chan struct{}), make(chan struct{})
			var released sync.Once
			unblock := func() { released.Do(func() { close(release) }) }
			defer unblock()
			var reads atomic.Int32
			load := func(ctx context.Context, id entities.UserID) (*entities.User, error) {
				if reads.Add(1) == 1 {
					close(started)
				}
				<-release
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				return &entities.User{ID: id, Email: "owner@example.test"}, nil
			}
			lookup := func(ctx context.Context) <-chan userLookupTestResult {
				result := make(chan userLookupTestResult, 1)
				go func() {
					user, err := cache.Load(ctx, "owner", load)
					result <- userLookupTestResult{user: user, err: err}
				}()
				return result
			}
			leaderCtx, cancelLeader := context.WithCancel(t.Context())
			defer cancelLeader()
			leader := lookup(leaderCtx)
			<-started
			if cancelled == "leader" {
				cancelLeader()
				require.ErrorIs(t, awaitUserLookupTestResult(t, leader).err, context.Canceled)
				follower := lookup(t.Context())
				unblock()
				result := awaitUserLookupTestResult(t, follower)
				require.NoError(t, result.err)
				require.Equal(t, entities.UserID("owner"), result.user.ID)
			} else {
				followerCtx, cancelFollower := context.WithCancel(t.Context())
				waiting := make(chan struct{})
				follower := lookup(&userLookupWaitContext{Context: followerCtx, waiting: waiting})
				select {
				case <-waiting:
				case <-time.After(time.Second):
					t.Fatal("follower did not start waiting for the shared read")
				}
				cancelFollower()
				require.ErrorIs(t, awaitUserLookupTestResult(t, follower).err, context.Canceled)
				unblock()
				result := awaitUserLookupTestResult(t, leader)
				require.NoError(t, result.err)
				require.Equal(t, entities.UserID("owner"), result.user.ID)
			}
			require.EqualValues(t, 1, reads.Load())
		})
	}
}

func TestUserLookupCacheReleasesCancelledSQLReservation(t *testing.T) {
	cache := newTestUserLookupCache(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, err := cache.load(ctx, "owner", func(ctx context.Context, _ entities.UserID) (*entities.User, error) {
		cancel()
		return nil, ctx.Err()
	})
	require.ErrorIs(t, err, context.Canceled)

	reads := 0
	for range 2 {
		user, err := cache.Load(t.Context(), "owner", func(_ context.Context, id entities.UserID) (*entities.User, error) {
			reads++
			return &entities.User{ID: id}, nil
		})
		require.NoError(t, err)
		require.Equal(t, entities.UserID("owner"), user.ID)
	}
	require.Equal(t, 1, reads)
}
