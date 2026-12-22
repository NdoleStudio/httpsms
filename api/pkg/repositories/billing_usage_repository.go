package repositories

import (
	"context"
	"time"

	"github.com/NdoleStudio/httpsms/pkg/entities"
)

// BillingUsageRepository loads and persists an entities.BillingUsage
type BillingUsageRepository interface {
	// RegisterSentMessage returns the billing window and counts after the increment.
	RegisterSentMessage(ctx context.Context, timestamp time.Time, userID entities.UserID) (*entities.BillingUsage, error)

	// RegisterReceivedMessage returns the billing window and counts after the increment.
	RegisterReceivedMessage(ctx context.Context, timestamp time.Time, userID entities.UserID) (*entities.BillingUsage, error)

	// GetCurrent returns the current billing usage by entities.UserID
	GetCurrent(ctx context.Context, userID entities.UserID) (*entities.BillingUsage, error)

	// GetHistory returns past billing usage by entities.UserID
	GetHistory(ctx context.Context, userID entities.UserID, params IndexParams) (*[]entities.BillingUsage, error)

	// DeleteAllForUser deletes all billing usage for an entities.UserID
	DeleteAllForUser(ctx context.Context, userID entities.UserID) error
}
