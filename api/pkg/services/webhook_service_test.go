package services

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/NdoleStudio/httpsms/pkg/events"
	"github.com/NdoleStudio/httpsms/pkg/repositories"
	"github.com/NdoleStudio/httpsms/pkg/telemetry"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type webhookRepositoryStub struct {
	repositories.WebhookRepository
}

func (webhookRepositoryStub) LoadByEvent(context.Context, entities.UserID, string, string) ([]*entities.Webhook, error) {
	return []*entities.Webhook{{URL: "https://webhook.example.com"}}, nil
}

func TestWebhookServiceSendBoundsErrorResponseBody(t *testing.T) {
	logger := &noopLogger{}
	tracer := telemetry.NewOtelLogger("test", logger)
	queue := &phoneNotificationEventQueue{}
	dispatcher := NewEventDispatcher(logger, tracer, nil, queue, PushQueueConfig{})
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return response(http.StatusInternalServerError, io.NopCloser(strings.NewReader(strings.Repeat("a", 1<<20)))), nil
	})}
	webhookService := NewWebhookService(logger, tracer, client, webhookRepositoryStub{}, dispatcher)
	event, err := (&service{}).createEvent(events.EventTypeMessagePhoneSent, "https://httpsms.test", events.MessagePhoneSentPayload{})
	require.NoError(t, err)

	require.NoError(t, webhookService.Send(context.Background(), "user-id", event, "+18005550199"))

	require.Len(t, queue.events, 1)
	payload := new(events.WebhookSendFailedPayload)
	require.NoError(t, queue.events[0].DataAs(payload))
	assert.Equal(t, strings.Repeat("a", 4096), payload.ErrorMessage)
}
