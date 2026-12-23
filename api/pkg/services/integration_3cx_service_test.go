package services

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/NdoleStudio/httpsms/pkg/events"
	"github.com/NdoleStudio/httpsms/pkg/repositories"
	"github.com/NdoleStudio/httpsms/pkg/telemetry"
	"github.com/stretchr/testify/require"
)

type integration3CXRepositoryStub struct {
	repositories.Integration3CxRepository
}

func (integration3CXRepositoryStub) Load(context.Context, entities.UserID) (*entities.Integration3CX, error) {
	return &entities.Integration3CX{WebhookURL: "https://3cx.example.com"}, nil
}

func TestIntegration3CXServiceSendHandlesFailedRequest(t *testing.T) {
	logger := &noopLogger{}
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("connection refused")
	})}
	integrationService := NewIntegration3CXService(logger, telemetry.NewOtelLogger("test", logger), client, integration3CXRepositoryStub{})
	event, err := (&service{}).createEvent(events.EventTypeMessagePhoneSent, "https://httpsms.test", events.MessagePhoneSentPayload{})
	require.NoError(t, err)

	require.NotPanics(t, func() {
		require.NoError(t, integrationService.Send(context.Background(), "user-id", event))
	})
}
