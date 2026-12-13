package telemetry

import (
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestGormQueryPrivacy(t *testing.T) {
	log, output := newCallerTestLogger(false)
	db, err := gorm.Open(postgres.Open("host=localhost dbname=test"), &gorm.Config{
		Logger: NewGormLogger(NewOtelLogger("test", log), log), DryRun: true, DisableAutomaticPing: true,
	})
	require.NoError(t, err)
	var rows []struct{ Content string }
	require.NoError(t, db.Table("messages").Where("content ILIKE ?", "private search phrase").Find(&rows).Error)
	require.Contains(t, output.String(), "content ILIKE")
	require.NotContains(t, output.String(), "private search phrase")
}
