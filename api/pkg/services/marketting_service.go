package services

import (
	"context"
	"fmt"
	"strings"

	semconv "go.opentelemetry.io/otel/semconv/v1.10.0"

	"firebase.google.com/go/auth"
	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/NdoleStudio/httpsms/pkg/repositories"
	"github.com/NdoleStudio/httpsms/pkg/telemetry"
	plunk "github.com/NdoleStudio/plunk-go"
	"github.com/NdoleStudio/stacktrace"
	"github.com/gofiber/fiber/v3"
)

// MarketingService handles marketing requests.
type MarketingService struct {
	logger         telemetry.Logger
	tracer         telemetry.Tracer
	authClient     *auth.Client
	plunkClient    *plunk.Client
	userRepository repositories.UserRepository
}

// NewMarketingService creates a new instance of the MarketingService
func NewMarketingService(
	logger telemetry.Logger,
	tracer telemetry.Tracer,
	authClient *auth.Client,
	plunkClient *plunk.Client,
	userRepository repositories.UserRepository,
) *MarketingService {
	return &MarketingService{
		logger:         logger.WithService(fmt.Sprintf("%T", &MarketingService{})),
		tracer:         tracer,
		authClient:     authClient,
		plunkClient:    plunkClient,
		userRepository: userRepository,
	}
}

// Plunk's search is a substring match, so never mutate the first result blindly.
func lookupPlunkContact(ctx context.Context, client *plunk.Client, email string) (*plunk.Contact, error) {
	email = strings.TrimSpace(email)
	if email == "" {
		return nil, stacktrace.NewError("cannot search Plunk without an email address")
	}
	params := map[string]string{"search": email, "limit": "100"}
	seen := make(map[string]bool)
	for {
		page, _, err := client.Contacts.List(ctx, params)
		if err != nil {
			return nil, stacktrace.Propagatef(err, "cannot search Plunk contacts")
		}
		if page.Data == nil {
			return nil, stacktrace.NewError("invalid Plunk contacts page")
		}
		for i := range page.Data {
			contact := &page.Data[i]
			if strings.EqualFold(strings.TrimSpace(contact.Email), email) {
				if contact.ID == "" {
					return nil, stacktrace.NewError("missing Plunk contact ID")
				}
				return contact, nil
			}
		}
		if !page.HasMore {
			return nil, nil
		}
		cursor := page.Cursor
		if cursor == "" && page.NextCursor != nil {
			cursor = *page.NextCursor
		}
		if cursor == "" || seen[cursor] {
			return nil, stacktrace.NewError("missing or repeated Plunk contacts cursor")
		}
		seen[cursor] = true
		params["cursor"] = cursor
	}
}

// UnsubscribePlunkContact opts out an existing contact, returning nil if absent.
func UnsubscribePlunkContact(ctx context.Context, client *plunk.Client, email string) (*plunk.Contact, error) {
	contact, err := lookupPlunkContact(ctx, client, email)
	if err != nil || contact == nil || (!contact.Subscribed && contact.SnoozedUntil == nil) {
		return contact, err
	}

	updated, _, err := client.Contacts.Update(ctx, contact.ID, &plunk.ContactUpdateRequest{Subscribed: new(false)})
	if err != nil {
		return nil, stacktrace.Propagatef(err, "cannot unsubscribe Plunk contact [%s]", contact.ID)
	}
	if updated.ID != contact.ID || updated.Subscribed || updated.SnoozedUntil != nil {
		return nil, stacktrace.NewErrorf("Plunk did not confirm unsubscribe for contact [%s]", contact.ID)
	}
	return updated, nil
}

// DeleteContact deletes the matching Plunk contact if present.
func (service *MarketingService) DeleteContact(ctx context.Context, email string) error {
	ctx, span, ctxLogger := service.tracer.StartWithLogger(ctx, service.logger)
	defer span.End()

	contact, err := lookupPlunkContact(ctx, service.plunkClient, email)
	if err != nil {
		return service.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "cannot search for contact with email [%s]", email))
	}

	if contact == nil {
		ctxLogger.Info(fmt.Sprintf("no contact found with email [%s], skipping deletion", email))
		return nil
	}

	if _, err = service.plunkClient.Contacts.Delete(ctx, contact.ID); err != nil {
		return service.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "cannot delete user with ID [%s] from contacts", contact.Data[string(semconv.EnduserIDKey)]))
	}

	ctxLogger.Info(fmt.Sprintf("deleted user with ID [%s] from as marketting contact with ID [%s]", contact.Data[string(semconv.EnduserIDKey)], contact.ID))
	return nil
}

// CreateContact adds a new user on the onboarding automation.
func (service *MarketingService) CreateContact(ctx context.Context, userID entities.UserID) error {
	ctx, span, ctxLogger := service.tracer.StartWithLogger(ctx, service.logger)
	defer span.End()

	// The account-created event can arrive after the user has opted out.
	user, err := service.userRepository.Load(ctx, userID)
	if err != nil {
		return service.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "cannot load newsletter preference for user [%s]", userID))
	}
	if !user.NotificationNewsletterEnabled {
		ctxLogger.Info(fmt.Sprintf("skipping marketing contact creation for opted-out user [%s]", userID))
		return nil
	}

	userRecord, err := service.authClient.GetUser(ctx, userID.String())
	if err != nil {
		return service.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "cannot get auth user with id [%s]", userID))
	}

	data := service.attributes(userRecord)
	data[string(semconv.ServiceNameKey)] = "httpsms.com"
	data[string(semconv.EnduserIDKey)] = userRecord.UID

	event, _, err := service.plunkClient.Tracker.TrackEvent(ctx, &plunk.TrackEventRequest{
		Email:      userRecord.Email,
		Event:      "contact.created",
		Subscribed: true,
		Data:       data,
	})
	if err != nil {
		return service.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "cannot create contact for user with id [%s]", userID))
	}

	ctxLogger.Info(fmt.Sprintf("user [%s] added to marketting list with contact ID [%s] and event ID [%s]", userID, event.Data.Contact, event.Data.Event))
	return nil
}

func (service *MarketingService) attributes(user *auth.UserRecord) map[string]any {
	name := strings.TrimSpace(user.DisplayName)
	if name == "" {
		return fiber.Map{}
	}

	parts := strings.Split(name, " ")
	if len(parts) == 1 {
		return fiber.Map{
			"firstName": name,
		}
	}

	return fiber.Map{
		"firstName": strings.Join(parts[0:len(parts)-1], " "),
		"lastName":  parts[len(parts)-1],
	}
}
