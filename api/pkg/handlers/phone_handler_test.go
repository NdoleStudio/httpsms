package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/NdoleStudio/httpsms/pkg/middlewares"
	"github.com/NdoleStudio/httpsms/pkg/repositories"
	"github.com/NdoleStudio/httpsms/pkg/services"
	"github.com/NdoleStudio/httpsms/pkg/telemetry"
	"github.com/NdoleStudio/httpsms/pkg/validators"
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type phoneHandlerPhoneRepositoryStub struct {
	repositories.PhoneRepository
	saved       bool
	indexParams *repositories.IndexParams
}

func (stub *phoneHandlerPhoneRepositoryStub) Index(_ context.Context, _ entities.UserID, params repositories.IndexParams) (*[]entities.Phone, error) {
	stub.indexParams = &params
	return &[]entities.Phone{}, nil
}

func (stub *phoneHandlerPhoneRepositoryStub) Load(_ context.Context, userID entities.UserID, phoneNumber string) (*entities.Phone, error) {
	return &entities.Phone{ID: uuid.New(), UserID: userID, PhoneNumber: phoneNumber}, nil
}

func (stub *phoneHandlerPhoneRepositoryStub) Save(context.Context, *entities.Phone) error {
	stub.saved = true
	return nil
}

type phoneHandlerAPIKeyRepositoryStub struct {
	repositories.PhoneAPIKeyRepository
	boundToOtherKey bool
	lookups         int
}

func (stub *phoneHandlerAPIKeyRepositoryStub) IsPhoneBoundToOtherKey(context.Context, entities.UserID, uuid.UUID, string) (bool, error) {
	stub.lookups++
	return stub.boundToOtherKey, nil
}

type phoneHandlerQueueStub struct{}

func (phoneHandlerQueueStub) Enqueue(context.Context, *services.PushQueueTask, time.Duration) (string, error) {
	return "", nil
}

func TestPhoneHandlerIndexPagination(t *testing.T) {
	for _, test := range []struct {
		name   string
		limit  string
		skip   string
		query  string
		status int
		want   int
	}{
		{name: "default", status: http.StatusOK, want: 10},
		{name: "minimum", limit: "1", status: http.StatusOK, want: 1},
		{name: "previous maximum", limit: "20", status: http.StatusOK, want: 20},
		{name: "above previous maximum", limit: "21", status: http.StatusOK, want: 21},
		{name: "fifty", limit: "50", status: http.StatusOK, want: 50},
		{name: "above fifty", limit: "51", status: http.StatusOK, want: 51},
		{name: "maximum and legacy limit", limit: "100", status: http.StatusOK, want: 100},
		{name: "above maximum", limit: "101", status: http.StatusOK, want: 100},
		{name: "larger limit preserves filters", limit: "1000", skip: "5", query: "+1800", status: http.StatusOK, want: 100},
		{name: "zero", limit: "0", status: http.StatusUnprocessableEntity},
		{name: "negative", limit: "-1", status: http.StatusUnprocessableEntity},
		{name: "not an integer", limit: "invalid", status: http.StatusUnprocessableEntity},
		{name: "overflow", limit: "999999999999999999999999999", status: http.StatusUnprocessableEntity},
		{name: "negative skip remains invalid", limit: "100", skip: "-1", status: http.StatusUnprocessableEntity},
		{name: "query remains validated", limit: "100", query: strings.Repeat("a", 101), status: http.StatusUnprocessableEntity},
	} {
		t.Run(test.name, func(t *testing.T) {
			logger := &messageThreadHandlerNoopLogger{}
			tracer := telemetry.NewOtelLogger("test", logger)
			phoneRepository := &phoneHandlerPhoneRepositoryStub{}
			handler := NewPhoneHandler(
				logger,
				tracer,
				services.NewPhoneService(logger, tracer, phoneRepository, nil),
				nil,
				validators.NewPhoneHandlerValidator(logger, tracer, nil),
			)
			app := fiber.New()
			app.Use(func(c fiber.Ctx) error {
				c.Locals(middlewares.ContextKeyAuthUserID, entities.AuthContext{ID: "user-id", Email: "user@example.com"})
				return c.Next()
			})
			handler.RegisterRoutes(app)
			query := url.Values{"limit": {test.limit}, "skip": {test.skip}, "query": {test.query}}
			request := httptest.NewRequest(http.MethodGet, "/v1/phones?"+query.Encode(), nil)

			response, err := app.Test(request)

			require.NoError(t, err)
			defer response.Body.Close()
			require.Equal(t, test.status, response.StatusCode)
			if test.status != http.StatusOK {
				assert.Nil(t, phoneRepository.indexParams)
				return
			}
			require.NotNil(t, phoneRepository.indexParams)
			assert.Equal(t, test.want, phoneRepository.indexParams.Limit)
			assert.Equal(t, test.query, phoneRepository.indexParams.Query)
			if test.skip == "5" {
				assert.Equal(t, 5, phoneRepository.indexParams.Skip)
			} else {
				assert.Zero(t, phoneRepository.indexParams.Skip)
			}
		})
	}
}

func TestPhoneHandlerUpsertFCMTokenAuthorization(t *testing.T) {
	const phoneNumber = "+18005550199"
	phoneAPIKeyID := uuid.New()
	for _, test := range []struct {
		name            string
		phoneAPIKeyID   *uuid.UUID
		phoneNumbers    []string
		boundToOtherKey bool
		status          int
		lookups         int
	}{
		{name: "user API key", boundToOtherKey: true, status: http.StatusOK},
		{name: "phone bound to the calling key", phoneAPIKeyID: &phoneAPIKeyID, phoneNumbers: []string{phoneNumber}, status: http.StatusOK, lookups: 1},
		{name: "phone not bound to any key", phoneAPIKeyID: &phoneAPIKeyID, status: http.StatusOK, lookups: 1},
		{name: "phone moved to another key while the scope is cached", phoneAPIKeyID: &phoneAPIKeyID, phoneNumbers: []string{phoneNumber}, boundToOtherKey: true, status: http.StatusUnauthorized, lookups: 1},
		{name: "phone bound to another key", phoneAPIKeyID: &phoneAPIKeyID, phoneNumbers: []string{"+18005550100"}, boundToOtherKey: true, status: http.StatusUnauthorized, lookups: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			logger := &messageThreadHandlerNoopLogger{}
			tracer := telemetry.NewOtelLogger("test", logger)
			phoneRepository := &phoneHandlerPhoneRepositoryStub{}
			phoneAPIKeyRepository := &phoneHandlerAPIKeyRepositoryStub{boundToOtherKey: test.boundToOtherKey}
			dispatcher := services.NewEventDispatcher(logger, tracer, nil, phoneHandlerQueueStub{}, services.PushQueueConfig{})
			handler := NewPhoneHandler(
				logger,
				tracer,
				services.NewPhoneService(logger, tracer, phoneRepository, dispatcher),
				services.NewPhoneAPIKeyService(logger, tracer, phoneRepository, phoneAPIKeyRepository),
				validators.NewPhoneHandlerValidator(logger, tracer, nil),
			)
			app := fiber.New()
			app.Use(func(c fiber.Ctx) error {
				c.Locals(middlewares.ContextKeyAuthUserID, entities.AuthContext{
					ID:            "user-id",
					Email:         "user@example.com",
					PhoneAPIKeyID: test.phoneAPIKeyID,
					PhoneNumbers:  test.phoneNumbers,
				})
				return c.Next()
			})
			handler.RegisterPhoneAPIKeyRoutes(app)
			request := httptest.NewRequest(http.MethodPut, "/v1/phones/fcm-token", strings.NewReader(`{"phone_number":"`+phoneNumber+`","fcm_token":"token","sim":"SIM1"}`))
			request.Header.Set("Content-Type", "application/json")

			response, err := app.Test(request)

			require.NoError(t, err)
			defer response.Body.Close()
			assert.Equal(t, test.status, response.StatusCode)
			assert.Equal(t, test.status == http.StatusOK, phoneRepository.saved)
			assert.Equal(t, test.lookups, phoneAPIKeyRepository.lookups)
		})
	}
}
