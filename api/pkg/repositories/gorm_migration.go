package repositories

import (
	"github.com/NdoleStudio/stacktrace"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// NewGormMigrationDB returns a session of db which can run AutoMigrate repeatedly on CockroachDB.
//
// CockroachDB reports unique indexes as UNIQUE constraints in information_schema. For a field tagged with
// uniqueIndex, GORM takes this as a leftover constraint and drops "uni_<table>_<column>", which was never created.
// See https://github.com/go-gorm/postgres/issues/89 and https://github.com/go-gorm/postgres/issues/287
func NewGormMigrationDB(db *gorm.DB) *gorm.DB {
	dialector, ok := db.Dialector.(*postgres.Dialector)
	if !ok {
		return db
	}

	// Session copies the config, so the dialector of the original db is not modified.
	session := db.Session(&gorm.Session{})
	session.Dialector = &migrationDialector{Dialector: dialector}
	return session
}

type migrationDialector struct {
	*postgres.Dialector
}

// Migrator returns a gorm.Migrator which only drops constraints that exist.
func (dialector *migrationDialector) Migrator(db *gorm.DB) gorm.Migrator {
	migrator := dialector.Dialector.Migrator(db)
	if postgresMigrator, ok := migrator.(postgres.Migrator); ok {
		return &gormMigrator{Migrator: postgresMigrator}
	}
	return migrator
}

type gormMigrator struct {
	postgres.Migrator
}

// DropConstraint drops the constraint if it exists.
func (migrator *gormMigrator) DropConstraint(value any, name string) error {
	if !migrator.HasConstraint(value, name) {
		return nil
	}
	if err := migrator.Migrator.DropConstraint(value, name); err != nil {
		return stacktrace.Propagatef(err, "cannot drop constraint [%s] on [%T]", name, value)
	}
	return nil
}
