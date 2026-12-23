package services

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/NdoleStudio/httpsms/pkg/repositories"
	"github.com/NdoleStudio/httpsms/pkg/telemetry"
	plunk "github.com/NdoleStudio/plunk-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type notificationUserRepository struct {
	repositories.UserRepository
	user      entities.User
	updateErr error
}

func (repo *notificationUserRepository) Load(context.Context, entities.UserID) (*entities.User, error) {
	user := repo.user
	return &user, nil
}

func (repo *notificationUserRepository) LoadFresh(ctx context.Context, id entities.UserID) (*entities.User, error) {
	return repo.Load(ctx, id)
}

func (repo *notificationUserRepository) Update(_ context.Context, user *entities.User) error {
	if repo.updateErr != nil {
		return repo.updateErr
	}
	repo.user = *user
	return nil
}

func TestMarketingService_DelayedAccountCreationRespectsNewsletterOptOut(t *testing.T) {
	logger := &testLogger{}
	repo := &notificationUserRepository{user: entities.User{ID: "user", NotificationNewsletterEnabled: false}}
	service := NewMarketingService(logger, telemetry.NewOtelLogger("test", logger), nil, nil, repo)
	require.NoError(t, service.CreateContact(t.Context(), "user"))
}

func TestUserService_UpdateNotificationSettings(t *testing.T) {
	for _, tc := range []struct {
		name            string
		enabled         bool
		saveErr         error
		plunkFails      bool
		noPlunk         bool
		wantUnsubscribe bool
	}{
		{name: "opt out", wantUnsubscribe: true},
		{name: "enabled does not resubscribe", enabled: true},
		{name: "Plunk not configured", noPlunk: true},
		{name: "save failed", saveErr: assert.AnError},
		{name: "Plunk failure preserves local opt-out", plunkFails: true, wantUnsubscribe: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &notificationUserRepository{
				user:      entities.User{ID: "user", Email: "user@example.com", NotificationNewsletterEnabled: true},
				updateErr: tc.saveErr,
			}
			var patched atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.True(t, tc.wantUnsubscribe)
				switch r.Method + " " + r.URL.Path {
				case "GET /contacts":
					assert.Equal(t, "user@example.com", r.URL.Query().Get("search"))
					switch r.URL.Query().Get("cursor") {
					case "":
						_, _ = io.WriteString(w, `{"data":[{"id":"other","email":"auser@example.com","subscribed":true}],"hasMore":true,"cursor":"next"}`)
					case "next":
						_, _ = io.WriteString(w, `{"data":[{"id":"contact","email":"User@example.com","subscribed":true}],"hasMore":false}`)
					default:
						http.Error(w, "unexpected cursor", http.StatusBadRequest)
					}
				case "PATCH /contacts/contact":
					body, err := io.ReadAll(r.Body)
					assert.NoError(t, err)
					assert.JSONEq(t, `{"subscribed":false}`, string(body))
					patched.Store(true)
					if tc.plunkFails {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}

					_, _ = io.WriteString(w, `{"id":"contact","email":"user@example.com","subscribed":false}`)
				default:
					http.Error(w, "unexpected request", http.StatusBadRequest)
				}
			}))
			defer server.Close()
			logger := &testLogger{}
			service := &UserService{
				logger:      logger,
				tracer:      telemetry.NewOtelLogger("test", logger),
				repository:  repo,
				plunkClient: plunk.New(plunk.WithBaseURL(server.URL)),
			}
			if tc.noPlunk {
				service.plunkClient = nil
			}

			_, err := service.UpdateNotificationSettings(t.Context(), "user", &UserNotificationUpdateParams{NewsletterEnabled: tc.enabled})
			if tc.saveErr != nil || tc.plunkFails {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.wantUnsubscribe, patched.Load())
			assert.Equal(t, tc.enabled || tc.saveErr != nil, repo.user.NotificationNewsletterEnabled)
		})
	}
}

func TestUnsubscribePlunkContact(t *testing.T) {
	for _, tc := range []struct {
		name, page, patchResponse string
		wantErr                   bool
	}{
		{name: "no exact match", page: `{"data":[{"id":"other","email":"auser@example.com","subscribed":true}],"hasMore":false}`},
		{name: "already opted out", page: `{"data":[{"id":"id","email":"user@example.com","subscribed":false}],"hasMore":false}`},
		{name: "repeated cursor", page: `{"data":[],"hasMore":true,"nextCursor":"same"}`, wantErr: true},
		{
			name:          "clear temporary snooze",
			page:          `{"data":[{"id":"id","email":"user@example.com","subscribed":false,"snoozedUntil":"2030-01-01T00:00:00Z"}],"hasMore":false}`,
			patchResponse: `{"id":"id","subscribed":false,"snoozedUntil":null}`,
		},
		{
			name:          "reject unconfirmed opt-out",
			page:          `{"data":[{"id":"id","email":"user@example.com","subscribed":true}],"hasMore":false}`,
			patchResponse: `{"id":"id","subscribed":true}`,
			wantErr:       true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var patched atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					_, _ = io.WriteString(w, tc.page)
					return
				}
				assert.Equal(t, "PATCH /contacts/id", r.Method+" "+r.URL.Path)
				patched.Store(true)
				_, _ = io.WriteString(w, tc.patchResponse)
			}))
			defer server.Close()
			_, err := UnsubscribePlunkContact(t.Context(), plunk.New(plunk.WithBaseURL(server.URL)), "user@example.com")
			assert.Equal(t, tc.wantErr, err != nil)
			assert.Equal(t, tc.patchResponse != "", patched.Load())
		})
	}
}
