//go:build integration

package repositories

import (
	"context"
	"os"
	"testing"

	"github.com/NdoleStudio/stacktrace"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

type migrationTestModel struct {
	ID         string `gorm:"primaryKey"`
	APIKey     string `gorm:"uniqueIndex:idx_migration_test_api_key;NOT NULL"`
	CustomerID string `gorm:"uniqueIndex:idx_migration_test_customer,where:customer_id <> ''"`
}

func (migrationTestModel) TableName() string {
	return "migration_test_models"
}

func TestNewGormMigrationDB(t *testing.T) {
	dsn := os.Getenv("TEST_HEARTBEAT_SQL_DSN")
	require.NotEmpty(t, dsn)
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{TranslateError: true})
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, pool.Close()) })

	setup := func(t *testing.T) *gorm.DB {
		t.Helper()
		require.NoError(t, db.Migrator().DropTable(&migrationTestModel{}))
		t.Cleanup(func() { require.NoError(t, db.Migrator().DropTable(&migrationTestModel{})) })
		migrationDB := NewGormMigrationDB(db)
		require.NoError(t, migrationDB.AutoMigrate(&migrationTestModel{}))
		return migrationDB
	}

	t.Run("repeated migrations keep unique indexes", func(t *testing.T) {
		migrationDB := setup(t)

		require.NoError(t, migrationDB.AutoMigrate(&migrationTestModel{}))

		require.True(t, db.Migrator().HasIndex(&migrationTestModel{}, "idx_migration_test_api_key"))
		require.True(t, db.Migrator().HasIndex(&migrationTestModel{}, "idx_migration_test_customer"))
		require.NoError(t, db.Create(&migrationTestModel{ID: "1", APIKey: "a"}).Error)
		require.NoError(t, db.Create(&migrationTestModel{ID: "2", APIKey: "b"}).Error)
		require.ErrorIs(t, db.Create(&migrationTestModel{ID: "3", APIKey: "a"}).Error, gorm.ErrDuplicatedKey)
	})

	t.Run("existing constraints are still dropped", func(t *testing.T) {
		migrationDB := setup(t)
		const constraint = "uni_migration_test_models_api_key"
		require.NoError(t, db.Exec("ALTER TABLE migration_test_models ADD CONSTRAINT uni_migration_test_models_api_key CHECK (api_key IS NOT NULL)").Error)

		require.NoError(t, migrationDB.Migrator().DropConstraint(&migrationTestModel{}, constraint))

		require.False(t, db.Migrator().HasConstraint(&migrationTestModel{}, constraint))
	})

	t.Run("database errors are returned", func(t *testing.T) {
		migrationDB := setup(t)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		err := migrationDB.WithContext(ctx).Migrator().DropConstraint(&migrationTestModel{}, "uni_migration_test_models_api_key")

		require.ErrorIs(t, stacktrace.RootCause(err), context.Canceled)
	})
}
