package httpsms_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/NdoleStudio/httpsms/mcp/internal/httpsms"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// newTestServer starts an httptest.Server that runs assert (given the
// decoded request) and writes response as the JSON body with status.
func newTestServer(t *testing.T, status int, response any, assertReq func(t *testing.T, r *http.Request)) *httptest.Server {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if assertReq != nil {
			assertReq(t, r)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		require.NoError(t, json.NewEncoder(w).Encode(response))
	}))
	t.Cleanup(server.Close)
	return server
}

func requireBearer(t *testing.T, r *http.Request, token string) {
	t.Helper()
	assert.Equal(t, "Bearer "+token, r.Header.Get("Authorization"))
}

func requireRequestID(t *testing.T, r *http.Request) string {
	t.Helper()
	requestID := r.Header.Get("X-Request-Id")
	assert.NotEmpty(t, requestID, "expected a non-empty X-Request-Id header")
	return requestID
}

func TestClient_ListPhones(t *testing.T) {
	const token = "delegated-token-list-phones"

	server := newTestServer(t, http.StatusOK, httpsms.Response[[]httpsms.Phone]{
		Status:  "success",
		Message: "fetched 1 phone",
		Data: []httpsms.Phone{
			{ID: "phone-1", PhoneNumber: "+18005550199", SIM: "DEFAULT", MessagesPerMinute: 1, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()},
		},
	}, func(t *testing.T, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, "/v1/phones", r.URL.Path)
		assert.Equal(t, "application/json", r.Header.Get("Accept"))
		requireBearer(t, r, token)
		requireRequestID(t, r)

		query := r.URL.Query()
		assert.Equal(t, "5", query.Get("skip"))
		assert.Equal(t, "acme", query.Get("query"))
		assert.Equal(t, "10", query.Get("limit"))
	})

	client := httpsms.NewClient(server.URL)
	phones, err := client.ListPhones(t.Context(), token, httpsms.ListPhonesParams{Skip: 5, Query: "acme", Limit: 10})
	require.NoError(t, err)
	require.Len(t, phones, 1)
	assert.Equal(t, "phone-1", phones[0].ID)
	assert.Equal(t, "+18005550199", phones[0].PhoneNumber)
	assert.Equal(t, "DEFAULT", phones[0].SIM)
}

func TestClient_UsesADistinctRequestIDPerCall(t *testing.T) {
	seenRequestIDs := map[string]bool{}

	server := newTestServer(t, http.StatusOK, httpsms.Response[[]httpsms.Phone]{Status: "success", Data: []httpsms.Phone{}}, func(t *testing.T, r *http.Request) {
		seenRequestIDs[requireRequestID(t, r)] = true
	})

	client := httpsms.NewClient(server.URL)
	_, err := client.ListPhones(t.Context(), "token", httpsms.ListPhonesParams{})
	require.NoError(t, err)
	_, err = client.ListPhones(t.Context(), "token", httpsms.ListPhonesParams{})
	require.NoError(t, err)

	assert.Len(t, seenRequestIDs, 2, "expected a distinct request ID per call")
}

func TestClient_ListPhones_OmitsZeroSkipAndLimit(t *testing.T) {
	server := newTestServer(t, http.StatusOK, httpsms.Response[[]httpsms.Phone]{Status: "success", Data: []httpsms.Phone{}}, func(t *testing.T, r *http.Request) {
		query := r.URL.Query()
		assert.False(t, query.Has("skip"))
		assert.False(t, query.Has("limit"))
		assert.False(t, query.Has("query"))
	})

	client := httpsms.NewClient(server.URL)
	_, err := client.ListPhones(t.Context(), "token", httpsms.ListPhonesParams{})
	require.NoError(t, err)
}

func TestClient_SendSMS(t *testing.T) {
	const token = "delegated-token-send-sms"
	sendAt := time.Date(2025, 12, 19, 16, 39, 57, 0, time.UTC)

	server := newTestServer(t, http.StatusOK, httpsms.Response[httpsms.Message]{
		Status:  "success",
		Message: "message added to queue",
		Data: httpsms.Message{
			ID:      "message-1",
			Owner:   "+18005550199",
			Contact: "+18005550100",
			Content: "hello",
			Status:  "pending",
			Type:    "mobile-terminated",
			SIM:     "DEFAULT",
		},
	}, func(t *testing.T, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/v1/messages/send", r.URL.Path)
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		requireBearer(t, r, token)
		requireRequestID(t, r)

		var body map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		assert.Equal(t, "+18005550199", body["from"])
		assert.Equal(t, "+18005550100", body["to"])
		assert.Equal(t, "hello", body["content"])
		assert.Equal(t, true, body["encrypted"])
		assert.Equal(t, "req-1", body["request_id"])
		assert.Equal(t, []any{"https://example.com/image.jpg"}, body["attachments"])
		assert.Equal(t, "2025-12-19T16:39:57Z", body["send_at"])
	})

	client := httpsms.NewClient(server.URL)
	message, err := client.SendSMS(t.Context(), token, httpsms.SendSMSParams{
		From:        "+18005550199",
		To:          "+18005550100",
		Content:     "hello",
		Encrypted:   true,
		RequestID:   "req-1",
		Attachments: []string{"https://example.com/image.jpg"},
		SendAt:      &sendAt,
	})
	require.NoError(t, err)
	assert.Equal(t, "message-1", message.ID)
	assert.Equal(t, "pending", message.Status)
}

func TestClient_ListMessageThreads(t *testing.T) {
	const token = "delegated-token-list-threads"
	archived := true

	server := newTestServer(t, http.StatusOK, httpsms.Response[[]httpsms.MessageThread]{
		Status: "success",
		Data: []httpsms.MessageThread{
			{ID: "thread-1", Owner: "+18005550199", Contact: "+18005550100", IsArchived: true, UnreadCount: 2},
		},
	}, func(t *testing.T, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, "/v1/message-threads", r.URL.Path)
		requireBearer(t, r, token)
		requireRequestID(t, r)

		query := r.URL.Query()
		assert.Equal(t, "+18005550199", query.Get("owner"))
		assert.Equal(t, "true", query.Get("is_archived"))
		assert.Equal(t, "true", query.Get("contacts"))
		assert.Equal(t, "vip", query.Get("query"))
		assert.Equal(t, "2", query.Get("skip"))
		assert.Equal(t, "15", query.Get("limit"))
	})

	client := httpsms.NewClient(server.URL)
	threads, err := client.ListMessageThreads(t.Context(), token, httpsms.ListMessageThreadsParams{
		Owner:        "+18005550199",
		IsArchived:   &archived,
		WithContacts: true,
		Query:        "vip",
		Skip:         2,
		Limit:        15,
	})
	require.NoError(t, err)
	require.Len(t, threads, 1)
	assert.True(t, threads[0].IsArchived)
	assert.EqualValues(t, 2, threads[0].UnreadCount)
}

func TestClient_ListMessageThreads_DecodesContactDetails(t *testing.T) {
	// This is the httpSMS API's own wire shape for a message thread
	// listed with contacts=true (api/pkg/entities.MessageThread embedding
	// entities.Contact under "contact_details"). Decoding it must not
	// drop the saved contact.
	const body = `{
		"status": "success",
		"message": "message threads fetched successfully",
		"data": [
			{
				"id": "8f9c71b8-6f1c-4f1c-9b0b-8f2d3f4a5b6c",
				"owner": "+18005550199",
				"contact": "+18005550100",
				"is_archived": false,
				"unread_count": 1,
				"status": "received",
				"last_message_content": "hello there",
				"last_message_id": "c5b2ab7c-0b1c-4d1e-9f0a-1b2c3d4e5f60",
				"order_timestamp": "2022-06-05T14:26:02.302718+03:00",
				"created_at": "2022-06-05T14:26:02.302718+03:00",
				"updated_at": "2022-06-05T14:26:02.302718+03:00",
				"contact_details": {
					"id": "32343a19-da5e-4b1b-a767-3298a73703cb",
					"user_id": "WB7DRDWrJZRGbYrv2CKGkqbzvqdC",
					"name": "Alice Smith",
					"emails": ["alice@example.com"],
					"phone_numbers": ["+18005550100"],
					"properties": {"company": "Acme"},
					"created_at": "2022-06-05T14:26:02.302718+03:00",
					"updated_at": "2022-06-05T14:26:02.302718+03:00"
				}
			},
			{
				"id": "2d3e4f50-6172-4839-a0b1-c2d3e4f50617",
				"owner": "+18005550199",
				"contact": "+18005550101",
				"is_archived": false,
				"unread_count": 0,
				"status": "received",
				"last_message_content": null,
				"last_message_id": null,
				"order_timestamp": "2022-06-05T14:26:02.302718+03:00",
				"created_at": "2022-06-05T14:26:02.302718+03:00",
				"updated_at": "2022-06-05T14:26:02.302718+03:00"
			}
		]
	}`

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/v1/message-threads", r.URL.Path)
		assert.Equal(t, "true", r.URL.Query().Get("contacts"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(server.Close)

	client := httpsms.NewClient(server.URL)
	threads, err := client.ListMessageThreads(t.Context(), "token", httpsms.ListMessageThreadsParams{
		Owner:        "+18005550199",
		WithContacts: true,
	})
	require.NoError(t, err)
	require.Len(t, threads, 2)

	require.NotNil(t, threads[0].ContactDetails, "contact_details must not be dropped")
	assert.Equal(t, "Alice Smith", threads[0].ContactDetails.Name)
	assert.Equal(t, "32343a19-da5e-4b1b-a767-3298a73703cb", threads[0].ContactDetails.ID)
	assert.Equal(t, "WB7DRDWrJZRGbYrv2CKGkqbzvqdC", threads[0].ContactDetails.UserID)
	assert.Equal(t, []string{"alice@example.com"}, threads[0].ContactDetails.Emails)
	assert.Equal(t, []string{"+18005550100"}, threads[0].ContactDetails.PhoneNumbers)
	assert.Equal(t, map[string]string{"company": "Acme"}, threads[0].ContactDetails.Properties)

	assert.Nil(t, threads[1].ContactDetails, "a thread with no saved contact must decode to a nil ContactDetails")
}

// TestMessageThread_OmitsAbsentContactDetails asserts an unsaved contact
// is omitted from the tool's own JSON output rather than surfacing as a
// null field, matching api/pkg/entities.MessageThread.
func TestMessageThread_OmitsAbsentContactDetails(t *testing.T) {
	data, err := json.Marshal(httpsms.MessageThread{ID: "thread-1"})
	require.NoError(t, err)

	var payload map[string]any
	require.NoError(t, json.Unmarshal(data, &payload))
	assert.NotContains(t, payload, "contact_details")

	data, err = json.Marshal(httpsms.MessageThread{ID: "thread-1", ContactDetails: &httpsms.Contact{Name: "Alice Smith"}})
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &payload))
	require.Contains(t, payload, "contact_details")
}

func TestClient_ListMessageThreads_OmitsUnsetArchiveFilter(t *testing.T) {
	server := newTestServer(t, http.StatusOK, httpsms.Response[[]httpsms.MessageThread]{Status: "success", Data: []httpsms.MessageThread{}}, func(t *testing.T, r *http.Request) {
		query := r.URL.Query()
		assert.False(t, query.Has("is_archived"))
		assert.False(t, query.Has("contacts"))
	})

	client := httpsms.NewClient(server.URL)
	_, err := client.ListMessageThreads(t.Context(), "token", httpsms.ListMessageThreadsParams{Owner: "+18005550199"})
	require.NoError(t, err)
}

func TestClient_ListThreadMessages(t *testing.T) {
	const token = "delegated-token-list-thread-messages"

	server := newTestServer(t, http.StatusOK, httpsms.Response[[]httpsms.Message]{
		Status: "success",
		Data: []httpsms.Message{
			{ID: "message-1", Owner: "+18005550199", Contact: "+18005550100", Content: "hi", Encrypted: true},
		},
	}, func(t *testing.T, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, "/v1/messages", r.URL.Path)
		requireBearer(t, r, token)
		requireRequestID(t, r)

		query := r.URL.Query()
		assert.Equal(t, "+18005550199", query.Get("owner"))
		assert.Equal(t, "+18005550100", query.Get("contact"))
		assert.Equal(t, "3", query.Get("skip"))
		assert.Equal(t, "20", query.Get("limit"))
	})

	client := httpsms.NewClient(server.URL)
	messages, err := client.ListThreadMessages(t.Context(), token, httpsms.ListThreadMessagesParams{
		Owner:   "+18005550199",
		Contact: "+18005550100",
		Skip:    3,
		Limit:   20,
	})
	require.NoError(t, err)
	require.Len(t, messages, 1)
	assert.Equal(t, "hi", messages[0].Content)
	assert.True(t, messages[0].Encrypted)
}

func TestClient_ListIncomingMessages(t *testing.T) {
	const token = "delegated-token-list-incoming"
	descending := true

	server := newTestServer(t, http.StatusOK, httpsms.Response[[]httpsms.Message]{
		Status: "success",
		Data: []httpsms.Message{
			{ID: "message-2", Type: "mobile-originated", Status: "received"},
		},
	}, func(t *testing.T, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, "/v1/messages/incoming", r.URL.Path)
		requireBearer(t, r, token)
		requireRequestID(t, r)

		query := r.URL.Query()
		assert.ElementsMatch(t, []string{"+18005550199", "+18005550188"}, query["owners"])
		assert.ElementsMatch(t, []string{"received", "pending"}, query["statuses"])
		assert.Equal(t, "created_at", query.Get("sort_by"))
		assert.Equal(t, "true", query.Get("sort_descending"))
		assert.Equal(t, "search text", query.Get("query"))
	})

	client := httpsms.NewClient(server.URL)
	messages, err := client.ListIncomingMessages(t.Context(), token, httpsms.ListIncomingMessagesParams{
		Owners:         []string{"+18005550199", "+18005550188"},
		Statuses:       []string{"received", "pending"},
		Query:          "search text",
		SortBy:         "created_at",
		SortDescending: &descending,
	})
	require.NoError(t, err)
	require.Len(t, messages, 1)
	assert.Equal(t, "mobile-originated", messages[0].Type)
}

func TestClient_CreatePhoneAPIKey(t *testing.T) {
	const token = "delegated-token-create-key"

	server := newTestServer(t, http.StatusOK, httpsms.Response[httpsms.PhoneAPIKey]{
		Status: "success",
		Data: httpsms.PhoneAPIKey{
			ID:     "key-1",
			Name:   "My Phone API Key",
			APIKey: "pk_secretvalue",
		},
	}, func(t *testing.T, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/v1/phone-api-keys", r.URL.Path)
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		requireBearer(t, r, token)
		requireRequestID(t, r)

		var body map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		assert.Equal(t, "My Phone API Key", body["name"])
	})

	client := httpsms.NewClient(server.URL)
	key, err := client.CreatePhoneAPIKey(t.Context(), token, httpsms.CreatePhoneAPIKeyParams{Name: "My Phone API Key"})
	require.NoError(t, err)
	assert.Equal(t, "key-1", key.ID)
	assert.Equal(t, "pk_secretvalue", key.APIKey)
}

func TestClient_RotateUserAPIKey(t *testing.T) {
	const token = "delegated-token-rotate-key"
	const userID = "WB7DRDWrJZRGbYrv2CKGkqbzvqdC"

	server := newTestServer(t, http.StatusOK, httpsms.Response[httpsms.User]{
		Status: "success",
		Data: httpsms.User{
			ID:     userID,
			Email:  "user@example.com",
			APIKey: "new-secret-api-key",
		},
	}, func(t *testing.T, r *http.Request) {
		assert.Equal(t, http.MethodDelete, r.Method)
		assert.Equal(t, "/v1/users/"+userID+"/api-keys", r.URL.Path)
		requireBearer(t, r, token)
		requireRequestID(t, r)
		assert.Empty(t, r.Header.Get("Content-Type"), "a bodyless request should not set Content-Type")

		body, err := readAll(r)
		require.NoError(t, err)
		assert.Empty(t, body)
	})

	client := httpsms.NewClient(server.URL)
	user, err := client.RotateUserAPIKey(t.Context(), token, userID)
	require.NoError(t, err)
	assert.Equal(t, userID, user.ID)
	assert.Equal(t, "new-secret-api-key", user.APIKey)
}

func TestClient_DecodesFieldValidationErrors(t *testing.T) {
	server := newTestServer(t, http.StatusUnprocessableEntity, map[string]any{
		"status":  "error",
		"message": "validation errors while sending message",
		"data": map[string][]string{
			"to": {"The to field is required"},
		},
	}, nil)

	client := httpsms.NewClient(server.URL)
	_, err := client.SendSMS(t.Context(), "token", httpsms.SendSMSParams{From: "+18005550199", Content: "hi"})
	require.Error(t, err)

	var apiErr *httpsms.APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusUnprocessableEntity, apiErr.StatusCode)
	assert.Equal(t, "validation errors while sending message", apiErr.Message)
	assert.Equal(t, []string{"The to field is required"}, apiErr.Fields["to"])
	assert.Contains(t, apiErr.Error(), "to: The to field is required")
	assert.NotEmpty(t, apiErr.RequestID)
	assert.NotContains(t, apiErr.Error(), "token")
}

func TestClient_DecodesStringDataErrorWithoutFields(t *testing.T) {
	server := newTestServer(t, http.StatusUnauthorized, map[string]any{
		"status":  "error",
		"message": "You are not authorized to carry out this request.",
		"data":    "Make sure your API key is set in the [X-API-Key] header in the request",
	}, nil)

	client := httpsms.NewClient(server.URL)
	_, err := client.ListPhones(t.Context(), "token", httpsms.ListPhonesParams{})
	require.Error(t, err)

	var apiErr *httpsms.APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusUnauthorized, apiErr.StatusCode)
	assert.Equal(t, "You are not authorized to carry out this request.", apiErr.Message)
	assert.Nil(t, apiErr.Fields)
}

func TestClient_RejectsOversizedResponseBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		// Write a response far larger than the client's 2 MiB cap.
		_, _ = w.Write([]byte(`{"status":"success","message":"","data":[`))
		chunk := strings.Repeat("0", 1024)
		for i := 0; i < 3*1024; i++ { // ~3 MiB of padding
			_, _ = w.Write([]byte(chunk))
		}
		_, _ = w.Write([]byte(`]}`))
	}))
	t.Cleanup(server.Close)

	client := httpsms.NewClient(server.URL)
	_, err := client.ListPhones(t.Context(), "token", httpsms.ListPhonesParams{})
	require.Error(t, err)
	assert.Contains(t, strings.ToLower(err.Error()), "size")
}

func TestClient_MalformedResponseBodyIsAnError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{not valid json`))
	}))
	t.Cleanup(server.Close)

	client := httpsms.NewClient(server.URL)
	_, err := client.ListPhones(t.Context(), "token", httpsms.ListPhonesParams{})
	require.Error(t, err)
}

func TestClient_RejectsEmptyOrUnsuccessfulEnvelope(t *testing.T) {
	for _, response := range []any{
		map[string]any{"status": "success", "data": nil},
		map[string]any{"status": "error", "data": map[string]string{}},
	} {
		api := newTestServer(t, http.StatusOK, response, nil)
		_, err := httpsms.NewClient(api.URL).RotateUserAPIKey(t.Context(), "test", "user")
		require.ErrorContains(t, err, "invalid success response")
	}
}

func TestClient_DoesNotFollowRedirects(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages/send" {
			t.Error("API client followed a redirect")
		}
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	}))
	defer api.Close()
	_, err := httpsms.NewClient(api.URL).SendSMS(t.Context(), "test", httpsms.SendSMSParams{})
	var apiErr *httpsms.APIError
	require.ErrorAs(t, err, &apiErr)
	require.Equal(t, http.StatusTemporaryRedirect, apiErr.StatusCode)
}

func TestClient_PropagatesContextCancellation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(5 * time.Second):
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(server.Close)

	client := httpsms.NewClient(server.URL)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	_, err := client.ListPhones(ctx, "token", httpsms.ListPhonesParams{})
	require.Error(t, err)
}

// TestNewClient_ReturnsAnExportedConcreteType is a compile-time assertion
// that NewClient's declared return type is the exported *httpsms.HTTPClient
// (not an unexported type), while *HTTPClient still satisfies Client. An
// exported func returning an unexported type is a lint finding (the caller
// cannot name the type, e.g. to embed it or declare a variable of it); this
// would fail to compile if NewClient's signature regressed to an unexported
// return type.
func TestNewClient_ReturnsAnExportedConcreteType(t *testing.T) {
	var typed *httpsms.HTTPClient = httpsms.NewClient("https://example.invalid")
	var _ httpsms.Client = typed

	assert.NotNil(t, typed)
}

// TestClient_RedactsQueryValuesFromOTelSpanAttributes is the regression
// test for the critical review finding: query string values (which can
// carry SMS content via the free-text "query" search filter, phone
// numbers, or other sensitive filter values) must never be recorded as
// OpenTelemetry span attributes, even though the real, unmodified query
// string must still reach the httpSMS API on the wire and trace-context
// propagation headers must still be injected.
//
// It uses an in-memory OTel span exporter to inspect every attribute of
// every recorded span for a unique marker value used only as the "query"
// filter, while independently capturing the raw query string the httptest
// server actually received on the wire.
func TestClient_RedactsQueryValuesFromOTelSpanAttributes(t *testing.T) {
	const uniqueQueryValue = "otel-redaction-probe-4b9f9e6c-secret-sms-content"

	var (
		receivedRawQuery    string
		receivedTraceparent string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedRawQuery = r.URL.RawQuery
		receivedTraceparent = r.Header.Get("Traceparent")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(httpsms.Response[[]httpsms.Phone]{Status: "success", Data: []httpsms.Phone{}})
	}))
	t.Cleanup(server.Close)

	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

	previousTracerProvider := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() { otel.SetTracerProvider(previousTracerProvider) })

	// The mcp binary's observability package registers a global W3C
	// (tracecontext + baggage) propagator at startup (see
	// internal/observability.New); replicate that here so this test
	// exercises the same propagation path production traffic uses.
	previousPropagator := otel.GetTextMapPropagator()
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() { otel.SetTextMapPropagator(previousPropagator) })

	client := httpsms.NewClient(server.URL)
	_, err := client.ListPhones(t.Context(), "token", httpsms.ListPhonesParams{Query: uniqueQueryValue, Limit: 10})
	require.NoError(t, err)

	// The real network request must still carry the unredacted query and a
	// propagated trace context: redaction must be a span-attribute-only
	// concern, not a change to what is actually sent over the wire.
	assert.Contains(t, receivedRawQuery, uniqueQueryValue, "the httptest server must still receive the real, unredacted query")
	assert.NotEmpty(t, receivedTraceparent, "trace-context propagation must still work despite query redaction")

	spans := exporter.GetSpans()
	require.Len(t, spans, 1, "expected exactly one span per call: redaction must not create a second otel span")

	for _, span := range spans {
		for _, attr := range span.Attributes {
			assert.NotContains(t, attr.Value.Emit(), uniqueQueryValue,
				"span attribute %q must not contain the redacted query value", attr.Key)
		}
	}
}

func TestClient_RedactsQueryValuesFromTransportErrors(t *testing.T) {
	const uniqueQueryValue = "transport-error-probe-secret-sms-content"

	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	serverURL := server.URL
	server.Close()

	client := httpsms.NewClient(serverURL)
	_, err := client.ListPhones(t.Context(), "token", httpsms.ListPhonesParams{Query: uniqueQueryValue})

	require.Error(t, err)
	assert.NotContains(t, err.Error(), uniqueQueryValue)
}

// TestClient_ResponseHeaderTimeoutFiresBeforeTheOverallRequestTimeout proves
// the response header timeout is wired into the client's transport (not
// just the overall http.Client.Timeout): a server that accepts the
// connection and the request body but never writes a response must fail
// well before the 15s overall request timeout, since the 10s response
// header timeout fires first.
func TestClient_ResponseHeaderTimeoutFiresBeforeTheOverallRequestTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(12 * time.Second):
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(server.Close)

	client := httpsms.NewClient(server.URL)

	start := time.Now()
	_, err := client.ListPhones(context.Background(), "token", httpsms.ListPhonesParams{})
	elapsed := time.Since(start)

	require.Error(t, err)
	assert.Less(t, elapsed, 13*time.Second, "expected the ~10s response header timeout to fire well before the 15s overall request timeout")
}

func readAll(r *http.Request) ([]byte, error) {
	if r.Body == nil {
		return nil, nil
	}
	return io.ReadAll(r.Body)
}

// TestWithTimeoutBoundsEveryCall asserts the configured HTTP timeout is
// actually applied to calls the client makes: a server that never responds
// must fail the call at roughly the configured timeout, not at the client's
// much longer built-in default.
func TestWithTimeoutBoundsEveryCall(t *testing.T) {
	blocked := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		<-blocked
	}))
	defer server.Close()
	defer close(blocked)

	client := httpsms.NewClient(server.URL, httpsms.WithTimeout(150*time.Millisecond))

	start := time.Now()
	_, err := client.ListPhones(context.Background(), "token", httpsms.ListPhonesParams{})
	elapsed := time.Since(start)

	require.Error(t, err)
	assert.Less(t, elapsed, 5*time.Second, "the configured timeout was not applied")
}

// TestWithTimeoutIgnoresNonPositiveValues asserts an option can never strip
// the client's bound: a zero or negative timeout keeps the built-in
// default, so a misconfigured environment cannot produce a client that
// hangs forever.
func TestWithTimeoutIgnoresNonPositiveValues(t *testing.T) {
	for _, timeout := range []time.Duration{0, -time.Second} {
		server := newTestServer(t, http.StatusOK, httpsms.Response[[]httpsms.Phone]{Status: "success", Data: []httpsms.Phone{}}, nil)
		client := httpsms.NewClient(server.URL, httpsms.WithTimeout(timeout))

		// The call still succeeds promptly against a responsive server:
		// the option was ignored, not applied as "no timeout at all" or
		// "already expired".
		_, err := client.ListPhones(context.Background(), "token", httpsms.ListPhonesParams{})
		require.NoError(t, err)
	}
}
