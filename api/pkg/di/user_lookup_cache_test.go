package di

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/NdoleStudio/httpsms/pkg/repositories"
	"github.com/NdoleStudio/httpsms/pkg/services"
	"github.com/NdoleStudio/stacktrace"
	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/ncruces/go-sqlite3/gormlite"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"gorm.io/gorm"
)

func newUserLookupTestContainers(t *testing.T) (*Container, *Container, *miniredis.Miniredis, *atomic.Int32) {
	t.Helper()
	t.Setenv("ENV", "local")
	server := miniredis.RunT(t)
	db, err := gorm.Open(gormlite.Open(":memory:"))
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	pool.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, pool.Close()) })
	require.NoError(t, db.AutoMigrate(&entities.User{}, &entities.StripeBilling{}, &entities.StripeEvent{}))
	subscriptionID := "sub_fixture"
	require.NoError(t, db.Create(&entities.User{
		ID: "owner", Email: "owner@example.test", APIKey: "fixture",
		SubscriptionName: entities.SubscriptionNameFree, SubscriptionID: &subscriptionID,
	}).Error)
	containers := make([]*Container, 2)
	for i := range containers {
		container := NewLiteContainer()
		container.db = db
		container.redisClient = redis.NewClient(&redis.Options{Addr: server.Addr(), MaxRetries: -1})
		t.Cleanup(func() { require.NoError(t, container.redisClient.Close()) })
		t.Cleanup(container.UserRistrettoCache().Close)
		containers[i] = container
	}
	reads := new(atomic.Int32)
	require.NoError(t, db.Callback().Query().After("gorm:query").Register("count_user_reads", func(tx *gorm.DB) {
		if tx.Statement.Table == "users" {
			reads.Add(1)
		}
	}))
	return containers[0], containers[1], server, reads
}

func TestUserLookupCacheSharesReadsBetweenInstances(t *testing.T) {
	first, second, _, reads := newUserLookupTestContainers(t)
	user, err := first.UserRepository().Load(t.Context(), "owner")
	require.NoError(t, err)
	user.Email = "not-persisted@example.test"
	*user.SubscriptionID = "not-persisted"

	user, err = second.UserRepository().Load(t.Context(), "owner")
	require.NoError(t, err)
	require.Equal(t, "owner@example.test", user.Email)
	require.Equal(t, "sub_fixture", *user.SubscriptionID)
	require.EqualValues(t, 1, reads.Load())
}

func TestUserLookupCacheInvalidatesCommittedWrites(t *testing.T) {
	for _, operation := range []string{"update", "rotate", "delete"} {
		t.Run(operation, func(t *testing.T) {
			first, second, _, _ := newUserLookupTestContainers(t)
			user, err := first.UserRepository().Load(t.Context(), "owner")
			require.NoError(t, err)
			writer := second.UserRepository()
			switch operation {
			case "update":
				user.SubscriptionName = entities.SubscriptionName5KMonthly
				user.NotificationWebhookEnabled = false
				require.NoError(t, writer.Update(t.Context(), user))
			case "rotate":
				user, err = writer.RotateAPIKey(t.Context(), user.ID)
				require.NoError(t, err)
				require.NotEqual(t, "fixture", user.APIKey)
			case "delete":
				require.NoError(t, writer.Delete(t.Context(), user))
			}
			loaded, err := first.UserRepository().Load(t.Context(), "owner")
			if operation == "delete" {
				require.Equal(t, repositories.ErrCodeNotFound, stacktrace.GetCode(err))
				require.Nil(t, loaded)
				return
			}
			require.NoError(t, err)
			require.Equal(t, user.APIKey, loaded.APIKey)
			require.Equal(t, user.SubscriptionName, loaded.SubscriptionName)
			require.Equal(t, user.NotificationWebhookEnabled, loaded.NotificationWebhookEnabled)
		})
	}
}

func TestUserLookupCacheExpiresWithoutExtendingOnReads(t *testing.T) {
	first, second, server, reads := newUserLookupTestContainers(t)
	_, err := first.UserRepository().Load(t.Context(), "owner")
	require.NoError(t, err)
	server.FastForward(50 * time.Second)
	_, err = second.UserRepository().Load(t.Context(), "owner")
	require.NoError(t, err)
	require.EqualValues(t, 1, reads.Load())

	require.NoError(t, first.db.Model(&entities.User{}).Where("id = ?", "owner").
		Update("subscription_name", entities.SubscriptionName5KMonthly).Error)
	server.FastForward(11 * time.Second)
	user, err := first.UserRepository().Load(t.Context(), "owner")
	require.NoError(t, err)
	require.Equal(t, entities.SubscriptionName5KMonthly, user.SubscriptionName)
	require.EqualValues(t, 2, reads.Load())
}

func TestUserLookupCacheInvalidatesStripeCommits(t *testing.T) {
	for _, operation := range []string{"update", "delete", "pending-settlement", "rollback"} {
		t.Run(operation, func(t *testing.T) {
			first, second, _, reads := newUserLookupTestContainers(t)
			_, err := first.UserRepository().Load(t.Context(), "owner")
			require.NoError(t, err)
			stripe := repositories.NewStripeBillingRepository(second.Logger(), second.Tracer(), second.db, second.UserLookupCache())
			update := func(user *entities.User, _ *entities.StripeBilling) error {
				user.SubscriptionName = entities.SubscriptionName5KMonthly
				switch operation {
				case "pending-settlement":
					return stacktrace.PropagateWithCode(assert.AnError, repositories.ErrCodeStripeSettlementPending, "settlement pending")
				case "rollback":
					return assert.AnError
				default:
					return nil
				}
			}
			if operation == "delete" {
				err = stripe.Delete(t.Context(), "owner", update)
			} else {
				err = stripe.Update(t.Context(), "owner", "event", update)
			}
			switch operation {
			case "pending-settlement":
				require.Equal(t, repositories.ErrCodeStripeSettlementPending, stacktrace.GetCode(err))
			case "rollback":
				require.Error(t, err)
			default:
				require.NoError(t, err)
			}
			loaded, err := first.UserRepository().Load(t.Context(), "owner")
			switch operation {
			case "delete":
				require.Equal(t, repositories.ErrCodeNotFound, stacktrace.GetCode(err))
				require.Nil(t, loaded)
			case "rollback":
				require.NoError(t, err)
				require.Equal(t, entities.SubscriptionNameFree, loaded.SubscriptionName)
				require.EqualValues(t, 2, reads.Load())
			default:
				require.NoError(t, err)
				require.Equal(t, entities.SubscriptionName5KMonthly, loaded.SubscriptionName)
			}
		})
	}
}

func TestUserLookupCacheDoesNotRepopulateAfterConcurrentWrite(t *testing.T) {
	for _, operation := range []string{"update", "delete"} {
		t.Run(operation, func(t *testing.T) {
			first, second, _, _ := newUserLookupTestContainers(t)
			started, release := make(chan struct{}), make(chan struct{})
			var released sync.Once
			unblock := func() { released.Do(func() { close(release) }) }
			defer unblock()
			var blocked atomic.Bool
			require.NoError(t, first.db.Callback().Query().After("gorm:query").Register("pause_user_read", func(tx *gorm.DB) {
				if tx.Statement.Table == "users" && blocked.CompareAndSwap(false, true) {
					close(started)
					<-release
				}
			}))
			finished := make(chan error, 1)
			go func() {
				_, err := first.UserRepository().Load(t.Context(), "owner")
				finished <- err
			}()
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("user lookup did not start")
			}
			user, err := second.UserRepository().LoadFresh(t.Context(), "owner")
			require.NoError(t, err)
			if operation == "delete" {
				require.NoError(t, second.UserRepository().Delete(t.Context(), user))
			} else {
				user.SubscriptionName = entities.SubscriptionName5KMonthly
				require.NoError(t, second.UserRepository().Update(t.Context(), user))
			}
			unblock()
			require.NoError(t, <-finished)
			loaded, err := second.UserRepository().Load(t.Context(), "owner")
			if operation == "delete" {
				require.Equal(t, repositories.ErrCodeNotFound, stacktrace.GetCode(err))
				require.Nil(t, loaded)
			} else {
				require.NoError(t, err)
				require.Equal(t, entities.SubscriptionName5KMonthly, loaded.SubscriptionName)
			}
		})
	}
}

func TestUserLookupCacheFallsBackWhenRedisIsUnavailable(t *testing.T) {
	first, _, server, reads := newUserLookupTestContainers(t)
	server.SetError("cache unavailable")
	for range 2 {
		user, err := first.UserRepository().Load(t.Context(), "owner")
		require.NoError(t, err)
		require.Equal(t, entities.SubscriptionNameFree, user.SubscriptionName)
	}
	require.EqualValues(t, 2, reads.Load())
	server.SetError("")
	for range 2 {
		_, err := first.UserRepository().Load(t.Context(), "owner")
		require.NoError(t, err)
	}
	require.EqualValues(t, 3, reads.Load())
}

func TestUserLookupCacheRejectsInvalidSnapshots(t *testing.T) {
	for _, invalid := range []string{"not json", `{"id":"another-user"}`} {
		t.Run(invalid, func(t *testing.T) {
			first, _, server, reads := newUserLookupTestContainers(t)
			_, err := first.UserRepository().Load(t.Context(), "owner")
			require.NoError(t, err)
			keys := server.Keys()
			require.Len(t, keys, 1)
			require.NoError(t, server.Set(keys[0], invalid))
			user, err := first.UserRepository().Load(t.Context(), "owner")
			require.NoError(t, err)
			require.Equal(t, entities.UserID("owner"), user.ID)
			require.Equal(t, "owner@example.test", user.Email)
			require.EqualValues(t, 2, reads.Load())
		})
	}
}

func TestUserLookupCacheDoesNotCacheDatabaseFailures(t *testing.T) {
	for _, failure := range []string{"not-found", "database-error"} {
		t.Run(failure, func(t *testing.T) {
			first, _, _, reads := newUserLookupTestContainers(t)
			id := entities.UserID("missing")
			if failure == "database-error" {
				id = "owner"
				require.NoError(t, first.db.Callback().Query().Before("gorm:query").Register("fail_user_read", func(tx *gorm.DB) {
					tx.AddError(errors.New("database unavailable"))
				}))
			}
			for range 2 {
				_, err := first.UserRepository().Load(t.Context(), id)
				require.Error(t, err)
			}
			require.EqualValues(t, 2, reads.Load())
			if failure == "database-error" {
				require.NoError(t, first.db.Callback().Query().Remove("fail_user_read"))
			} else {
				require.NoError(t, first.UserRepository().Store(t.Context(), &entities.User{ID: id, APIKey: "new-key"}))
			}
			user, err := first.UserRepository().Load(t.Context(), id)
			require.NoError(t, err)
			require.Equal(t, id, user.ID)
			require.EqualValues(t, 3, reads.Load())
		})
	}
}

func TestUserLookupCacheKeepsMutationReadsFresh(t *testing.T) {
	first, _, _, _ := newUserLookupTestContainers(t)
	_, err := first.UserRepository().Load(t.Context(), "owner")
	require.NoError(t, err)
	require.NoError(t, first.db.Model(&entities.User{}).Where("id = ?", "owner").
		Update("subscription_name", entities.SubscriptionName5KMonthly).Error)
	user, created, err := first.UserRepository().LoadOrStore(t.Context(), entities.AuthContext{ID: "owner"})
	require.NoError(t, err)
	require.False(t, created)
	require.Equal(t, entities.SubscriptionName5KMonthly, user.SubscriptionName)

	service := services.NewUserService(first.Logger(), first.Tracer(), first.UserRepository(),
		nil, nil, nil, nil, nil, nil, nil, nil)
	user, err = service.UpdateNotificationSettings(t.Context(), "owner", &services.UserNotificationUpdateParams{})
	require.NoError(t, err)
	require.Equal(t, entities.SubscriptionName5KMonthly, user.SubscriptionName)
	user, err = first.UserRepository().LoadFresh(t.Context(), "owner")
	require.NoError(t, err)
	require.Equal(t, entities.SubscriptionName5KMonthly, user.SubscriptionName)
}

func TestUserLookupCacheInvalidatesAfterRequestCancellation(t *testing.T) {
	first, second, _, _ := newUserLookupTestContainers(t)
	_, err := first.UserRepository().Load(t.Context(), "owner")
	require.NoError(t, err)
	require.NoError(t, first.db.Model(&entities.User{}).Where("id = ?", "owner").
		Update("subscription_name", entities.SubscriptionName5KMonthly).Error)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	first.UserLookupCache().Invalidate(ctx, "owner")
	user, err := second.UserRepository().Load(t.Context(), "owner")
	require.NoError(t, err)
	require.Equal(t, entities.SubscriptionName5KMonthly, user.SubscriptionName)
}

func TestUserLookupCacheReducesSMSBillingCheckReads(t *testing.T) {
	first, second, _, reads := newUserLookupTestContainers(t)
	require.NoError(t, first.db.AutoMigrate(&entities.BillingUsage{}))
	now := time.Now().UTC()
	require.NoError(t, first.db.Create(&entities.BillingUsage{
		ID: uuid.New(), UserID: "owner", StartTimestamp: now.Add(-time.Hour), EndTimestamp: now.Add(time.Hour),
	}).Error)
	for _, container := range []*Container{first, second} {
		billing := services.NewBillingService(container.Logger(), container.Tracer(), nil, nil, nil,
			repositories.NewGormBillingUsageRepository(container.Logger(), container.Tracer(), container.db),
			container.UserRepository())
		for range 10 {
			require.Nil(t, billing.IsEntitled(t.Context(), "owner"))
		}
	}
	require.EqualValues(t, 1, reads.Load())
}

func TestUserLookupCachePreservesSnapshotAfterFailedWrite(t *testing.T) {
	for _, operation := range []string{"update", "rotate"} {
		t.Run(operation, func(t *testing.T) {
			first, second, _, reads := newUserLookupTestContainers(t)
			user, err := first.UserRepository().Load(t.Context(), "owner")
			require.NoError(t, err)
			require.NoError(t, first.db.Callback().Update().Before("gorm:update").Register("reject_user_update", func(tx *gorm.DB) {
				tx.AddError(assert.AnError)
			}))
			if operation == "update" {
				user.SubscriptionName = entities.SubscriptionName5KMonthly
				err = second.UserRepository().Update(t.Context(), user)
			} else {
				_, err = second.UserRepository().RotateAPIKey(t.Context(), user.ID)
			}
			require.Error(t, err)
			before := reads.Load()
			loaded, err := first.UserRepository().Load(t.Context(), "owner")
			require.NoError(t, err)
			require.Equal(t, entities.SubscriptionNameFree, loaded.SubscriptionName)
			require.Equal(t, "fixture", loaded.APIKey)
			require.Equal(t, before, reads.Load())
		})
	}
}

func TestRedisTracingOmitsCachedUserContents(t *testing.T) {
	t.Setenv("ENV", "local")
	t.Setenv("REDIS_URL", "redis://"+miniredis.RunT(t).Addr())
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	t.Cleanup(func() {
		otel.SetTracerProvider(previous)
		require.NoError(t, provider.Shutdown(context.Background()))
	})
	container := NewLiteContainer()
	client := container.RedisClient()
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	require.NoError(t, client.Set(t.Context(), "cached-user", `{"api_key":"fixture-secret"}`, time.Minute).Err())
	spans := recorder.Ended()
	require.NotEmpty(t, spans)
	for _, span := range spans {
		for _, attribute := range span.Attributes() {
			require.NotContains(t, attribute.Value.Emit(), "fixture-secret")
		}
	}
}
