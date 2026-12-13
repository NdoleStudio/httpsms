//go:build integration

package repositories

import (
	"os"
	"sync"
	"testing"
	"time"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/NdoleStudio/httpsms/pkg/telemetry"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestHeartbeatMonitorConcurrentCreate(t *testing.T) {
	logger := &messageThreadTestLogger{}
	tracer := telemetry.NewOtelLogger("test", logger)
	t.Run("SQL", func(t *testing.T) {
		dsn := os.Getenv("TEST_HEARTBEAT_SQL_DSN")
		require.NotEmpty(t, dsn)
		db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{TranslateError: true})
		require.NoError(t, err)
		pool, err := db.DB()
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, pool.Close()) })
		require.NoError(t, db.AutoMigrate(&entities.HeartbeatMonitor{}))
		testConcurrentMonitorCreate(t, NewGormHeartbeatMonitorRepository(logger, tracer, db), func(loser *entities.HeartbeatMonitor) {
			require.ErrorIs(t, db.WithContext(t.Context()).Create(loser).Error, gorm.ErrDuplicatedKey)
		})
	})
	t.Run("MongoDB", func(t *testing.T) {
		uri := os.Getenv("TEST_HEARTBEAT_MONGODB_URI")
		require.NotEmpty(t, uri)
		db, err := NewMongoDB(uri)
		require.NoError(t, err)
		defer func() { require.NoError(t, db.Client().Disconnect(t.Context())) }()
		testConcurrentMonitorCreate(t, NewMongoHeartbeatMonitorRepository(logger, tracer, db), func(loser *entities.HeartbeatMonitor) {
			_, err := db.Collection(collectionHeartbeatMonitors).InsertOne(t.Context(), loser)
			require.True(t, mongo.IsDuplicateKeyError(err), "expected duplicate key, got %v", err)
		})
	})
}

func testConcurrentMonitorCreate(t *testing.T, repo HeartbeatMonitorRepository, checkDuplicate func(*entities.HeartbeatMonitor)) {
	t.Helper()
	ctx := t.Context()
	userID := entities.UserID(uuid.NewString())
	defer func() { require.NoError(t, repo.DeleteAllForUser(ctx, userID)) }()

	first := entities.HeartbeatMonitor{
		ID: uuid.New(), PhoneID: uuid.New(), UserID: userID, Owner: "+18005550199",
		QueueID: "scheduled", PhoneOnline: true, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	second := first
	second.ID, second.QueueID, second.PhoneOnline = uuid.New(), "replacement", false
	candidates := [2]entities.HeartbeatMonitor{first, second}
	var inserted [2]bool
	var errs [2]error
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range candidates {
		wg.Go(func() {
			<-start
			inserted[i], errs[i] = repo.CreateIfAbsent(ctx, &candidates[i])
		})
	}
	close(start)
	wg.Wait()

	require.NoError(t, errs[0])
	require.NoError(t, errs[1])
	require.NotEqual(t, inserted[0], inserted[1], "exactly one insert must win")
	winner, loser := first, second
	if inserted[1] {
		winner, loser = second, first
	}
	saved, err := repo.Load(ctx, userID, first.Owner)
	require.NoError(t, err)
	require.Equal(t, winner.ID, saved.ID)
	require.Equal(t, winner.QueueID, saved.QueueID)
	require.Equal(t, winner.PhoneOnline, saved.PhoneOnline)
	exists, err := repo.Exists(ctx, userID, loser.ID)
	require.NoError(t, err)
	require.False(t, exists, "losing monitor must not be stored")
	checkDuplicate(&loser)
}
