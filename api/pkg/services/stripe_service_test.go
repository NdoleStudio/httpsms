package services

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/NdoleStudio/httpsms/pkg/events"
	"github.com/NdoleStudio/httpsms/pkg/repositories"
	"github.com/NdoleStudio/httpsms/pkg/telemetry"
	"github.com/NdoleStudio/lemonsqueezy-go"
	"github.com/NdoleStudio/stacktrace"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/ncruces/go-sqlite3/gormlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stripe/stripe-go/v87"
	"github.com/stripe/stripe-go/v87/webhook"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

const stripePrices = `{"5k-monthly":"price_1","5k-yearly":"price_2","10k-monthly":"price_3","10k-yearly":"price_4","20k-monthly":"price_5","20k-yearly":"price_6","50k-monthly":"price_7","100k-monthly":"price_8","200k-monthly":"price_9"}`

func stripeEnv(t *testing.T) {
	t.Setenv("ENV", "local")
	t.Setenv("STRIPE_SANDBOX", "true")
	t.Setenv("STRIPE_SECRET_KEY", "sk_test_fixture")
	t.Setenv("STRIPE_WEBHOOK_SECRET", "whsec_fixture")
	t.Setenv("STRIPE_WEB_URL", "http://localhost:3000")
	t.Setenv("STRIPE_PRICE_IDS", stripePrices)
}

func TestStripeConfiguration(t *testing.T) {
	for _, tc := range []struct{ key, value string }{
		{"ENV", "production"},
		{"STRIPE_SECRET_KEY", "sk_live_invalid"},
		{"STRIPE_WEBHOOK_SECRET", ""},
		{"STRIPE_WEB_URL", "https://localhost.example.org"},
		{"STRIPE_WEB_URL", "http://localhost:3000/path"},
		{"STRIPE_PRICE_IDS", "{}"},
		{"STRIPE_PRICE_IDS", `{"5k-monthly":"price_extra",` + stripePrices[1:]},
		{"STRIPE_PRICE_IDS", strings.Replace(stripePrices, "price_1", "price_2", 1)},
		{"STRIPE_PRICE_IDS", strings.Replace(stripePrices, "5k-yearly", "pro-lifetime", 1)},
	} {
		t.Run(tc.key, func(t *testing.T) {
			stripeEnv(t)
			t.Setenv(tc.key, tc.value)
			_, err := NewStripeService(&testLogger{}, nil, nil)
			require.Error(t, err)
		})
	}
	t.Setenv("STRIPE_SANDBOX", "")
	s, err := NewStripeService(nil, nil, nil)
	require.NoError(t, err)
	status, err := s.Status(t.Context(), "owner")
	require.NoError(t, err)
	require.False(t, status.Enabled)
	_, err = s.Checkout(t.Context(), "owner", "5k-monthly")
	require.Error(t, err)
}

type stripeFixture struct {
	*StripeService
	db                                                                  *gorm.DB
	session, payment, subscription, invoice, price, invoicePrice, owner string
	cancel, failCheckout, failFetch                                     bool
	replayComplete, autoAdvance, failInvoiceLookup                      bool
	earlierDraft, failCustomer                                          bool
	rejectedParam                                                       string
	earlierOpen                                                         bool
	finalizingDraft                                                     bool
	paginated, discountedHistory, extraItem                             bool
	discountedSubtotal                                                  int
	anchor                                                              int64
	checkoutLines                                                       string
	paidHistory                                                         []string
	paidStart, paidEnd                                                  int64
	prorationStart                                                      int64
	checkouts, expirations, customers                                   int
	keys                                                                []string
}

func newStripeFixture(t *testing.T) *stripeFixture {
	t.Helper()
	db, err := gorm.Open(gormlite.Open(":memory:"))
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	pool.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, pool.Close()) })
	return stripeFixtureDB(t, db)
}

func stripeFixtureDB(t *testing.T, db *gorm.DB) *stripeFixture {
	t.Helper()
	stripeEnv(t)
	require.NoError(t, db.AutoMigrate(&entities.User{}, &entities.StripeBilling{}, &entities.StripeEvent{}, &entities.BillingUsage{}))
	require.NoError(t, db.Create(&entities.User{ID: "owner", SubscriptionName: "free", Email: "test@example.org", APIKey: "test"}).Error)
	logger := &testLogger{}
	tracer := telemetry.NewOtelLogger("test", logger)
	s, err := NewStripeService(logger, tracer, repositories.NewStripeBillingRepository(logger, tracer, db))
	require.NoError(t, err)
	f := &stripeFixture{
		StripeService: s, db: db, owner: "owner",
		session: "open", payment: "unpaid", subscription: "active", invoice: "open",
		price: "price_1", invoicePrice: "price_1",
	}
	server := httptest.NewServer(f.handler(t))
	t.Cleanup(server.Close)
	s.client = stripe.NewClient("sk_test_fixture", stripe.WithBackends(stripe.NewBackendsWithConfig(&stripe.BackendConfig{
		URL: stripe.String(server.URL), MaxNetworkRetries: stripe.Int64(0), LeveledLogger: &stripe.LeveledLogger{Level: stripe.LevelNull},
	})))
	return f
}

func (f *stripeFixture) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		assert.NoError(t, r.ParseForm())
		switch r.Method + " " + r.URL.Path {
		case "POST /v1/customers":
			f.createCustomer(t, w, r)
		case "POST /v1/checkout/sessions":
			f.createSession(t, w, r)
		case fmt.Sprintf("GET /v1/checkout/sessions/cs_%d", f.checkouts):
			f.getSession(t, w, r)
		case fmt.Sprintf("POST /v1/checkout/sessions/cs_%d/expire", f.checkouts):
			f.expireSession(t, w)
		case "GET /v1/subscriptions/sub_1":
			f.getSubscription(t, w, r)
		case "GET /v1/invoices/in_1/lines", "GET /v1/invoices/in_past0/lines":
			f.listInvoiceLines(t, w, r)
		case "GET /v1/invoices":
			f.listInvoices(t, w, r)
		case "POST /v1/billing_portal/sessions":
			f.createPortalSession(t, w, r)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}
}

func (f *stripeFixture) createCustomer(t *testing.T, w http.ResponseWriter, r *http.Request) {
	f.customers++
	assert.NotEmpty(t, r.Header.Get("Idempotency-Key"))
	assert.Equal(t, "owner", r.Form.Get("metadata[user_id]"))
	if f.failCustomer {
		w.Header().Set("Request-Id", "req_customer")
		http.Error(w, `{"error":{"type":"api_error","message":"private fixture data","code":"rate_limit"}}`, http.StatusServiceUnavailable)
		return
	}
	_, _ = fmt.Fprint(w, `{"id":"cus_1","metadata":{"user_id":"owner"}}`)
}

func (f *stripeFixture) createSession(t *testing.T, w http.ResponseWriter, r *http.Request) {
	key := r.Header.Get("Idempotency-Key")
	assert.NotEmpty(t, key)
	f.keys = append(f.keys, key)
	assert.Equal(t, "cus_1", r.Form.Get("customer"))
	assert.Equal(t, "subscription", r.Form.Get("mode"))
	assert.Equal(t, "true", r.Form.Get("managed_payments[enabled]"))
	assert.Equal(t, "true", r.Form.Get("allow_promotion_codes"))
	assert.Equal(t, "owner", r.Form.Get("metadata[user_id]"))
	assert.Equal(t, "owner", r.Form.Get("subscription_data[metadata][user_id]"))
	assert.Equal(t, "1", r.Form.Get("line_items[0][quantity]"))
	assert.Equal(t, f.price, r.Form.Get("line_items[0][price]"))
	assert.Equal(t, "http://localhost:3000/billing?stripe=success", r.Form.Get("success_url"))
	assert.Equal(t, "http://localhost:3000/billing?stripe=cancel", r.Form.Get("cancel_url"))

	if f.failCheckout {
		http.Error(w, `{"error":{"message":"lost response"}}`, http.StatusServiceUnavailable)
		return
	}
	if f.rejectedParam != "" {
		http.Error(w, fmt.Sprintf(`{"error":{"message":"Invalid checkout parameter","type":"invalid_request_error","param":%q}}`, f.rejectedParam), http.StatusBadRequest)
		return
	}
	f.checkoutLines = fmt.Sprintf(`{"data":[{"quantity":1,"price":{"id":%q}}]}`, r.Form.Get("line_items[0][price]"))
	if f.replayComplete {
		f.checkouts, f.session = 1, "complete"
	} else {
		f.checkouts++
		f.session = "open"
	}
	f.writeSession(w)
}

func (f *stripeFixture) getSession(t *testing.T, w http.ResponseWriter, r *http.Request) {
	if f.session == "complete" {
		assert.Contains(t, r.URL.RawQuery, "line_items")
	}
	f.writeSession(w)
}

func (f *stripeFixture) expireSession(t *testing.T, w http.ResponseWriter) {
	assert.Equal(t, "open", f.session)
	f.session = "expired"
	f.expirations++
	f.writeSession(w)
}

func (f *stripeFixture) writeSession(w http.ResponseWriter) {
	sub := "null"
	if f.session == "complete" {
		sub = `"sub_1"`
	}
	_, _ = fmt.Fprintf(w, `{"id":"cs_%d","mode":"subscription","customer":"cus_1","status":%q,"payment_status":%q,"subscription":%s,"metadata":{"user_id":"owner"},"url":"https://checkout.stripe.com/%d","line_items":%s}`, f.checkouts, f.session, f.payment, sub, f.checkouts, f.checkoutLines)
}

func (f *stripeFixture) createPortalSession(t *testing.T, w http.ResponseWriter, r *http.Request) {
	assert.Equal(t, "cus_1", r.Form.Get("customer"))
	assert.Equal(t, "http://localhost:3000/billing?stripe=portal", r.Form.Get("return_url"))
	assert.NotEmpty(t, r.Header.Get("Idempotency-Key"))
	_, _ = fmt.Fprint(w, `{"customer":"cus_1","url":"https://billing.stripe.com/session"}`)
}

func (f *stripeFixture) getSubscription(t *testing.T, w http.ResponseWriter, r *http.Request) {
	if f.failFetch {
		http.Error(w, `{"error":{"message":"retry"}}`, http.StatusServiceUnavailable)
		return
	}
	assert.Contains(t, r.URL.RawQuery, "latest_invoice")
	extra := ""
	if f.extraItem {
		extra = `,{"quantity":2,"price":{"id":"price_other"}}`
	}
	_, _ = fmt.Fprintf(w, `{"id":"sub_1","customer":"cus_1","metadata":{"user_id":%q},"status":%q,"cancel_at_period_end":%t,"billing_cycle_anchor":%d,
			"items":{"data":[{"quantity":1,"price":{"id":%q},"current_period_end":2000000000}%s]},
			"latest_invoice":{"id":"in_1","customer":"cus_1","status":%q,"auto_advance":%t,"parent":{"subscription_details":{"subscription":"sub_1"}},
			"lines":{"has_more":%t,"data":[{"id":"il_first","pricing":{"price_details":{"price":%q}},"quantity":1,"amount":1000}]}}}`,
		f.owner, f.subscription, f.cancel, f.anchor, f.price, extra, f.invoice, f.autoAdvance, f.paginated, f.invoicePrice)
}

func (f *stripeFixture) listInvoiceLines(t *testing.T, w http.ResponseWriter, r *http.Request) {
	if r.Form.Get("starting_after") == "" {
		_, _ = fmt.Fprint(w, `{"object":"list","has_more":true,"data":[{"id":"il_first","amount":-100,"quantity":1}]}`)
		return
	}
	assert.Equal(t, "il_first", r.Form.Get("starting_after"))
	_, _ = fmt.Fprint(w, `{"object":"list","has_more":false,"data":[{"id":"il_last","amount":1000,"quantity":1,"pricing":{"price_details":{"price":"price_3"}},"period":{"end":1900000000}}]}`)
}

func (f *stripeFixture) listInvoices(t *testing.T, w http.ResponseWriter, r *http.Request) {
	assert.Equal(t, "sub_1", r.Form.Get("subscription"))
	assert.Equal(t, "cus_1", r.Form.Get("customer"))
	if f.failInvoiceLookup {
		http.Error(w, `{"error":{"message":"invoice lookup failed"}}`, http.StatusServiceUnavailable)
		return
	}
	switch status := r.Form.Get("status"); status {
	case "draft":
		if f.earlierDraft {
			_, _ = fmt.Fprint(w, `{"object":"list","data":[{"id":"in_draft","status":"draft","customer":"cus_1","auto_advance":true,"parent":{"subscription_details":{"subscription":"sub_1"}}}]}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"object":"list","data":[]}`)
	case "open":
		f.writeOpenInvoices(w)
	default:
		assert.Equal(t, "paid", status)
		f.writePaidInvoices(w)
	}
}

func (f *stripeFixture) writeOpenInvoices(w http.ResponseWriter) {
	if f.finalizingDraft {
		// The previously invisible draft finalizes after the open snapshot.
		f.earlierDraft, f.earlierOpen = false, true
	} else if f.earlierOpen {
		_, _ = fmt.Fprint(w, `{"object":"list","data":[{"id":"in_earlier","status":"open","customer":"cus_1","auto_advance":false,"parent":{"subscription_details":{"subscription":"sub_1"}}}]}`)
		return
	}
	_, _ = fmt.Fprint(w, `{"object":"list","data":[]}`)
}

func (f *stripeFixture) writePaidInvoices(w http.ResponseWriter) {
	switch {
	case f.paidStart > 0:
		f.writePaidPeriod(w)
	case f.discountedHistory:
		_, _ = fmt.Fprintf(w, `{"object":"list","data":[{"id":"in_past0","status":"paid","customer":"cus_1","parent":{"subscription_details":{"subscription":"sub_1"}},"lines":{"data":[
				{"amount":0,"quantity":1,"pricing":{"price_details":{"price":"price_1"}}},
				{"amount":0,"subtotal":%d,"quantity":1,"pricing":{"price_details":{"price":"price_3"}}}
			]}},{"id":"in_original","status":"paid","customer":"cus_1","parent":{"subscription_details":{"subscription":"sub_1"}},
			"lines":{"data":[{"amount":1000,"quantity":1,"pricing":{"price_details":{"price":"price_1"}}}]}}]}`, f.discountedSubtotal)
	case f.paginated && f.subscription == "past_due":
		_, _ = fmt.Fprint(w, `{"object":"list","data":[{"id":"in_past0","status":"paid","customer":"cus_1","parent":{"subscription_details":{"subscription":"sub_1"}},"lines":{"has_more":true,"data":[{"id":"il_first","quantity":1,"amount":-100}]}}]}`)
	default:
		f.writePaidHistory(w)
	}
}

func (f *stripeFixture) writePaidPeriod(w http.ResponseWriter) {
	_, _ = fmt.Fprint(w, `{"object":"list","data":[`)
	if f.prorationStart > 0 {
		_, _ = fmt.Fprintf(w, `{"id":"in_change","status":"paid","customer":"cus_1","parent":{"subscription_details":{"subscription":"sub_1"}},
				"lines":{"data":[{"amount":500,"quantity":1,"parent":{"subscription_item_details":{"subscription":"sub_1","proration":true}},
				"pricing":{"price_details":{"price":"price_3"}},"period":{"start":%d,"end":%d}}]}},`, f.prorationStart, f.paidEnd)
	}
	_, _ = fmt.Fprintf(w, `{"id":"in_original","status":"paid","customer":"cus_1","parent":{"subscription_details":{"subscription":"sub_1"}},
			"lines":{"data":[{"amount":1000,"quantity":1,"parent":{"subscription_item_details":{"subscription":"sub_1","proration":false}},
			"pricing":{"price_details":{"price":"price_1"}},"period":{"start":%d,"end":%d}}]}}]}`, f.paidStart, f.paidEnd)
}

func (f *stripeFixture) writePaidHistory(w http.ResponseWriter) {
	_, _ = fmt.Fprint(w, `{"object":"list","data":[`)
	for i, price := range f.paidHistory {
		if i > 0 {
			_, _ = fmt.Fprint(w, ",")
		}
		_, _ = fmt.Fprintf(w, `{"id":"in_past%d","status":"paid","customer":"cus_1","parent":{"subscription_details":{"subscription":"sub_1"}},
				"lines":{"data":[{"amount":-500,"quantity":1,"pricing":{"price_details":{"price":"price_9"}}},
				{"amount":500,"quantity":1,"parent":{"type":"invoice_item_details","invoice_item_details":{}},"pricing":{"price_details":{"price":"price_8"}}},
				{"amount":1000,"quantity":1,"parent":{"type":"subscription_item_details","subscription_item_details":{"subscription":"sub_1"}},"pricing":{"price_details":{"price":%q}},"period":{"end":1900000000}}]}}`, i, price)
	}
	_, _ = fmt.Fprint(w, `]}`)
}

func (f *stripeFixture) checkout5KMonthly(t *testing.T) {
	t.Helper()
	_, err := f.Checkout(t.Context(), "owner", "5k-monthly")
	require.NoError(t, err)
}

func (f *stripeFixture) user(t *testing.T) entities.User {
	var user entities.User
	require.NoError(t, f.db.Where("id = ?", "owner").First(&user).Error)
	return user
}

func (f *stripeFixture) event(t *testing.T, id, kind, customer string, live bool) error {
	t.Helper()
	obj := map[string]any{"id": "sub_1", "customer": customer}
	switch {
	case strings.HasPrefix(kind, "checkout."):
		obj["id"], obj["subscription"] = "cs_1", "sub_1"
	case strings.HasPrefix(kind, "invoice."):
		obj["id"], obj["parent"] = "in_1", map[string]any{"subscription_details": map[string]string{"subscription": "sub_1"}}
	}
	return f.signedEvent(t, id, kind, obj, live)
}

func (f *stripeFixture) signedEvent(t *testing.T, id, kind string, obj map[string]any, live bool) error {
	t.Helper()
	body, err := json.Marshal(map[string]any{"id": id, "object": "event", "type": kind, "livemode": live, "api_version": stripe.APIVersion, "data": map[string]any{"object": obj}})
	require.NoError(t, err)
	sig := webhook.GenerateTestSignedPayload(&webhook.UnsignedPayload{Payload: body, Secret: "whsec_fixture"})
	return f.Event(t.Context(), body, sig.Header)
}

func TestStripeUnrelatedInvoices(t *testing.T) {
	f := newStripeFixture(t)
	for _, parent := range []any{nil, map[string]any{"subscription_details": nil}} {
		require.NotPanics(t, func() {
			assert.NoError(t, f.signedEvent(t, "evt_one_off", "invoice.paid", map[string]any{"id": "in_other", "customer": "cus_1", "parent": parent}, false))
		})
	}
}

func TestStripeGuestCheckout(t *testing.T) {
	f := newStripeFixture(t)
	require.NoError(t, f.signedEvent(t, "evt_guest", "checkout.session.completed", map[string]any{
		"id": "cs_guest", "mode": "payment", "customer": nil, "subscription": nil,
	}, false))
}

func TestStripeZeroCreditProration(t *testing.T) {
	var invoice stripe.Invoice
	require.NoError(t, json.Unmarshal([]byte(`{"status":"paid","parent":{"subscription_details":{"subscription":"sub_1"}},"lines":{"data":[
			{"amount":0,"quantity":1,"parent":{"subscription_item_details":{"subscription":"sub_1","proration":true,"proration_details":{"credited_items":{"invoice":"in_old"}}}},"pricing":{"price_details":{"price":"price_1"}}},
			{"amount":0,"quantity":1,"parent":{"subscription_item_details":{"subscription":"sub_1","proration":true}},"pricing":{"price_details":{"price":"price_3"}}}
		]}}`), &invoice))
	paid, err := (&StripeService{}).paidItem(t.Context(), &invoice, "price_1")
	require.NoError(t, err)
	require.Equal(t, "price_3", paid.price)
}

func TestStripeInvoiceItemProration(t *testing.T) {
	var invoice stripe.Invoice
	require.NoError(t, json.Unmarshal([]byte(`{"status":"paid","parent":{"subscription_details":{"subscription":"sub_1"}},"lines":{"data":[
		{"amount":1000,"quantity":1,"parent":{"invoice_item_details":{"subscription":"sub_1","proration":false}},"pricing":{"price_details":{"price":"price_9"}}},
		{"amount":500,"quantity":1,"parent":{"invoice_item_details":{"subscription":"sub_other","proration":true}},"pricing":{"price_details":{"price":"price_8"}}},
		{"amount":0,"quantity":1,"parent":{"invoice_item_details":{"subscription":"sub_1","proration":true,"proration_details":{"credited_items":{"invoice":"in_old"}}}},"pricing":{"price_details":{"price":"price_1"}}},
		{"amount":500,"quantity":1,"parent":{"invoice_item_details":{"subscription":"sub_1","proration":true}},"pricing":{"price_details":{"price":"price_3"}},"period":{"start":1800000000,"end":1900000000}}
	]}}`), &invoice))
	paid, err := (&StripeService{}).paidItem(t.Context(), &invoice, "price_3")
	require.NoError(t, err)
	require.Equal(t, "price_3", paid.price)
	require.Zero(t, paid.anchorDay)
}

func TestStripeFinalizingDraftBlocksRelease(t *testing.T) {
	f := newStripeFixture(t)
	f.earlierDraft, f.finalizingDraft = true, true
	state := entities.StripeBilling{CustomerID: "cus_1", SubscriptionID: "sub_1"}
	settled, err := f.settled(t.Context(), &state, &stripe.Invoice{Status: "paid"})
	require.NoError(t, err)
	require.False(t, settled)
}

func TestStripeClassicProration(t *testing.T) {
	for _, amount := range []int{0, 500} {
		t.Run(fmt.Sprint(amount), func(t *testing.T) {
			f := newStripeFixture(t)
			var sub stripe.Subscription
			require.NoError(t, json.Unmarshal([]byte(fmt.Sprintf(`{
				"id":"sub_1","status":"active","items":{"data":[{"price":{"id":"price_3"},"quantity":1,"current_period_end":2000000000}]},
				"latest_invoice":{"status":"paid","parent":{"subscription_details":{"subscription":"sub_1"}},"lines":{"data":[
					{"amount":0,"quantity":1,"parent":{"subscription_item_details":{"subscription":"sub_1","proration":true}},"pricing":{"price_details":{"price":"price_1"}}},
					{"amount":%d,"quantity":1,"parent":{"subscription_item_details":{"subscription":"sub_1","proration":true}},"pricing":{"price_details":{"price":"price_3"}}}
				]}}}`, amount)), &sub))
			user := entities.User{SubscriptionName: entities.SubscriptionName5KMonthly}
			billing := entities.StripeBilling{SubscriptionID: "sub_1", CustomerID: "cus_1"}
			require.NoError(t, f.applySubscription(t.Context(), &user, &billing, &sub))
			require.Equal(t, entities.SubscriptionName10KMonthly, user.SubscriptionName)
		})
	}
}

func TestStripeInvoiceLinePagination(t *testing.T) {
	for _, status := range []string{"active", "past_due"} {
		t.Run(status, func(t *testing.T) {
			f := newStripeFixture(t)
			f.checkout5KMonthly(t)
			f.session, f.price, f.invoice, f.subscription, f.paginated = "complete", "price_3", "paid", status, true
			if status == "past_due" {
				f.invoice = "open"
			}
			require.NoError(t, f.event(t, "evt_paid", "invoice.paid", "cus_1", false))
			require.Equal(t, entities.SubscriptionName10KMonthly, f.user(t).SubscriptionName)
		})
	}
}

func TestStripeFirstDeliveryAfterDiscountAndFailedUpgrade(t *testing.T) {
	for _, tc := range []struct {
		subtotal int
		want     entities.SubscriptionName
	}{
		{500, entities.SubscriptionName10KMonthly},
		{0, entities.SubscriptionName5KMonthly},
	} {
		t.Run(fmt.Sprint(tc.subtotal), func(t *testing.T) {
			f := newStripeFixture(t)
			f.checkout5KMonthly(t)
			f.session, f.price, f.subscription, f.invoice = "complete", "price_5", "past_due", "open"
			f.discountedHistory, f.discountedSubtotal = true, tc.subtotal
			require.NoError(t, f.event(t, "evt_late", "invoice.payment_failed", "cus_1", false))
			require.Equal(t, tc.want, f.user(t).SubscriptionName)
		})
	}
}

func TestStripeAmbiguousHistoricalDiscount(t *testing.T) {
	f := newStripeFixture(t)
	f.checkout5KMonthly(t)
	f.session, f.price, f.invoicePrice, f.invoice = "complete", "price_3", "price_3", "paid"
	require.NoError(t, f.event(t, "evt_paid", "invoice.paid", "cus_1", false))
	f.price, f.subscription, f.invoice, f.discountedHistory = "price_5", "past_due", "open", true
	require.NoError(t, f.event(t, "evt_failed", "invoice.payment_failed", "cus_1", false))
	require.Equal(t, entities.SubscriptionName10KMonthly, f.user(t).SubscriptionName)
}

func TestStripeFailedIntervalChangeUsesPaidAnchorOnFirstDelivery(t *testing.T) {
	f := newStripeFixture(t)
	f.checkout5KMonthly(t)
	f.paidStart = time.Date(2026, time.January, 31, 0, 0, 0, 0, time.UTC).Unix()
	f.paidEnd = time.Date(2026, time.February, 28, 0, 0, 0, 0, time.UTC).Unix()
	f.anchor = time.Date(2026, time.February, 4, 0, 0, 0, 0, time.UTC).Unix()
	f.session, f.price, f.invoice, f.subscription = "complete", "price_2", "open", "past_due"
	require.NoError(t, f.event(t, "evt_failed", "invoice.payment_failed", "cus_1", false))
	var state entities.StripeBilling
	require.NoError(t, f.db.First(&state).Error)
	require.Equal(t, 31, state.BillingAnchorDay)
	require.Equal(t, f.paidEnd, f.user(t).SubscriptionRenewsAt.Unix())
	f.invoice, f.invoicePrice, f.subscription = "paid", "price_2", "active"
	require.NoError(t, f.event(t, "evt_recovered", "invoice.paid", "cus_1", false))
	require.NoError(t, f.db.First(&state).Error)
	require.Equal(t, 4, state.BillingAnchorDay)
}

func TestStripePaidProrationKeepsFullCycleAnchor(t *testing.T) {
	for _, tc := range []struct {
		name          string
		start, change time.Time
		day           int
	}{
		{"mid-month", time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC), time.Date(2026, 2, 10, 0, 0, 0, 0, time.UTC), 31},
		{"cross-month", time.Date(2025, 2, 28, 0, 0, 0, 0, time.UTC), time.Date(2026, 1, 30, 0, 0, 0, 0, time.UTC), 28},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStripeFixture(t)
			f.checkout5KMonthly(t)
			f.paidStart, f.prorationStart = tc.start.Unix(), tc.change.Unix()
			f.paidEnd = time.Date(2026, 2, 28, 0, 0, 0, 0, time.UTC).Unix()
			f.anchor = time.Date(2026, 2, 14, 0, 0, 0, 0, time.UTC).Unix()
			f.session, f.price, f.invoice, f.subscription = "complete", "price_2", "open", "past_due"
			require.NoError(t, f.event(t, "evt_failed", "invoice.payment_failed", "cus_1", false))
			var state entities.StripeBilling
			require.NoError(t, f.db.First(&state).Error)
			require.Equal(t, tc.day, state.BillingAnchorDay)
			require.Equal(t, entities.SubscriptionName10KMonthly, f.user(t).SubscriptionName)
		})
	}
}

func TestStripeOriginalAnchorSurvivesShortMonth(t *testing.T) {
	f := newStripeFixture(t)
	f.checkout5KMonthly(t)
	f.anchor = time.Date(2026, time.January, 31, 0, 0, 0, 0, time.UTC).Unix()
	f.session, f.invoice = "complete", "paid"
	require.NoError(t, f.event(t, "evt_paid", "invoice.paid", "cus_1", false))
	var state entities.StripeBilling
	require.NoError(t, f.db.First(&state).Error)
	require.Equal(t, 31, state.BillingAnchorDay)
	f.anchor, f.invoice, f.subscription, f.paidHistory = 0, "open", "past_due", []string{"price_1"}
	require.NoError(t, f.event(t, "evt_retry", "invoice.payment_failed", "cus_1", false))
	require.NoError(t, f.db.First(&state).Error)
	require.Equal(t, 31, state.BillingAnchorDay)
}

func TestStripeCustomerlessReservation(t *testing.T) {
	for _, mode := range []string{"enabled", "disabled", "lemon"} {
		t.Run(mode, func(t *testing.T) {
			f := newStripeFixture(t)
			f.failCustomer = true
			_, err := f.Checkout(t.Context(), "owner", "5k-monthly")
			require.Error(t, err)
			if mode == "disabled" {
				f.client = nil
			}
			if mode != "lemon" {
				status, err := f.Status(t.Context(), "owner")
				require.NoError(t, err)
				require.False(t, status.Pending)
			}
			users := &UserService{stripe: f.StripeService, tracer: f.tracer}
			require.NoError(t, users.StartSubscription(t.Context(), &events.UserSubscriptionCreatedPayload{UserID: "owner", SubscriptionName: "pro-monthly", SubscriptionID: "123"}))
			require.Equal(t, "123", *f.user(t).SubscriptionID)
		})
	}
}

func TestStripeEarlierDraftBlocksSettlement(t *testing.T) {
	f := newStripeFixture(t)
	ctx := t.Context()
	f.checkout5KMonthly(t)
	f.session, f.invoice, f.subscription, f.earlierDraft = "complete", "paid", "canceled", true
	require.NoError(t, f.event(t, "evt_deleted", "customer.subscription.deleted", "cus_1", false))
	require.Error(t, f.deleteUser(ctx, "owner"))
	f.earlierDraft = false
	require.NoError(t, f.deleteUser(ctx, "owner"))
}

func TestStripeUnmappedPriceCannotKeepPaidAccess(t *testing.T) {
	for _, status := range []string{"unpaid", "canceled"} {
		t.Run(status, func(t *testing.T) {
			f := newStripeFixture(t)
			f.checkout5KMonthly(t)
			f.session, f.invoice = "complete", "paid"
			require.NoError(t, f.event(t, "evt_paid", "invoice.paid", "cus_1", false))
			require.Equal(t, entities.SubscriptionName5KMonthly, f.user(t).SubscriptionName)
			f.price, f.subscription, f.extraItem = "price_unknown", status, true
			require.NoError(t, f.event(t, "evt_end", "customer.subscription.updated", "cus_1", false))
			require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)
		})
	}
}

func TestStripeCustomerRetryStartsCheckoutWindow(t *testing.T) {
	f := newStripeFixture(t)
	f.failCustomer = true
	_, err := f.Checkout(t.Context(), "owner", "5k-monthly")
	require.Error(t, err)
	var sdkErr *stripe.Error
	assert.ErrorAs(t, err, &sdkErr)
	assert.ErrorContains(t, err, "rate_limit")
	assert.NotContains(t, err.Error(), "private fixture data")
	require.NoError(t, f.db.Model(&entities.StripeBilling{}).Where("user_id = ?", "owner").Update("attempt_at", time.Now().Add(-25*time.Hour)).Error)
	f.failCustomer = false
	url, err := f.Checkout(t.Context(), "owner", "5k-monthly")
	require.NoError(t, err)
	require.NotEmpty(t, url)
}

func TestStripeAmbiguousDeletionConflict(t *testing.T) {
	f := newStripeFixture(t)
	f.failCheckout = true
	_, err := f.Checkout(t.Context(), "owner", "5k-monthly")
	require.Error(t, err)
	require.NoError(t, f.db.Model(&entities.StripeBilling{}).Where("user_id = ?", "owner").Update("attempt_at", time.Now().Add(-25*time.Hour)).Error)
	require.Equal(t, ErrStripePending, stacktrace.RootCause(f.deleteUser(t.Context(), "owner")))
}

func TestStripeTransactionRetriesSerializationFailure(t *testing.T) {
	f := newStripeFixture(t)
	attempts := 0
	err := f.repo.Update(t.Context(), "owner", "evt_retry", func(_ *entities.User, b *entities.StripeBilling) error {
		attempts++
		if attempts == 1 {
			b.Pending = true
			return &pq.Error{Code: "40001"}
		}
		require.False(t, b.Pending)
		b.CustomerID = "cus_retry"
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, 2, attempts)
	owner, err := f.repo.UserID(t.Context(), "cus_retry")
	require.NoError(t, err)
	require.Equal(t, entities.UserID("owner"), owner)
}

func TestStripeUnknownCustomerVsDatabaseError(t *testing.T) {
	f := newStripeFixture(t)
	require.NoError(t, f.event(t, "evt_other", "invoice.paid", "cus_other", false))
	require.NoError(t, f.db.Migrator().DropTable(&entities.StripeBilling{}))
	require.Error(t, f.event(t, "evt_unknown", "invoice.paid", "cus_other", false))
}

func TestStripePastDueUsesLastPaidPlan(t *testing.T) {
	f := newStripeFixture(t)
	f.checkout5KMonthly(t)
	f.session, f.invoice, f.payment = "complete", "paid", "paid"
	require.NoError(t, f.event(t, "evt_first", "invoice.paid", "cus_1", false))
	f.subscription, f.invoice, f.price, f.invoicePrice = "past_due", "open", "price_3", "price_3"
	f.paidHistory = []string{"price_1", "price_3"}
	require.NoError(t, f.event(t, "evt_unpaid_upgrade", "invoice.payment_failed", "cus_1", false))
	require.Equal(t, entities.SubscriptionName5KMonthly, f.user(t).SubscriptionName)
	f.paidHistory = []string{"price_3", "price_1"}
	require.NoError(t, f.event(t, "evt_delayed_upgrade", "invoice.paid", "cus_1", false))
	user := f.user(t)
	require.Equal(t, entities.SubscriptionName10KMonthly, user.SubscriptionName)
	require.Equal(t, "past_due", *user.SubscriptionStatus)
	require.Equal(t, int64(1900000000), user.SubscriptionRenewsAt.Unix())
}

func TestStripeActiveDelayedFirstDelivery(t *testing.T) {
	for _, status := range []string{"open", "void"} {
		t.Run(status, func(t *testing.T) {
			f := newStripeFixture(t)
			f.checkout5KMonthly(t)
			f.session, f.invoice, f.price, f.invoicePrice = "complete", status, "price_3", "price_3"
			f.paidHistory = []string{"price_1"}
			require.NoError(t, f.event(t, "evt_late", "invoice.paid", "cus_1", false))
			user := f.user(t)
			require.Equal(t, entities.SubscriptionName5KMonthly, user.SubscriptionName)
			require.Equal(t, int64(1900000000), user.SubscriptionRenewsAt.Unix())
		})
	}
}

func TestStripeExpiredReservation(t *testing.T) {
	for _, path := range []string{"status", "webhook", "lemon"} {
		t.Run(path, func(t *testing.T) {
			f := newStripeFixture(t)
			ctx := t.Context()
			f.checkout5KMonthly(t)
			f.session = "expired"
			switch path {
			case "status":
				_, err := f.Status(ctx, "owner")
				require.NoError(t, err)
			case "webhook":
				require.NoError(t, f.event(t, "evt_expired", "checkout.session.expired", "cus_1", false))
			case "lemon":
				users := &UserService{stripe: f.StripeService, tracer: f.tracer}
				require.NoError(t, users.StartSubscription(ctx, &events.UserSubscriptionCreatedPayload{UserID: "owner", SubscriptionName: "ultra-yearly", SubscriptionID: "123"}))
				require.Equal(t, entities.SubscriptionNameUltraYearly, f.user(t).SubscriptionName)
			}
			var state entities.StripeBilling
			require.NoError(t, f.db.First(&state).Error)
			require.Empty(t, state.AttemptID)
			require.Equal(t, "cus_1", state.CustomerID)
		})
	}
}

func TestStripeDisabledReservation(t *testing.T) {
	f := newStripeFixture(t)
	ctx := t.Context()
	f.checkout5KMonthly(t)
	t.Setenv("STRIPE_SANDBOX", "")
	disabled, err := NewStripeService(nil, f.tracer, f.repo)
	require.NoError(t, err)
	status, err := disabled.Status(ctx, "owner")
	require.NoError(t, err)
	require.Equal(t, StripeStatus{Pending: true}, status)
	users := &UserService{stripe: disabled, tracer: f.tracer}
	creation := &events.UserSubscriptionCreatedPayload{UserID: "owner", SubscriptionName: "ultra-yearly", SubscriptionID: "123"}
	require.Error(t, users.StartSubscription(ctx, creation))
	require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)

	f.session = "expired"
	_, err = f.Status(ctx, "owner")
	require.NoError(t, err)
	status, err = disabled.Status(ctx, "owner")
	require.NoError(t, err)
	require.Equal(t, StripeStatus{}, status)
	require.NoError(t, users.StartSubscription(ctx, creation))
	require.Equal(t, entities.SubscriptionNameUltraYearly, f.user(t).SubscriptionName)
}

func TestStripeCanceledDraftRenewal(t *testing.T) {
	f := newStripeFixture(t)
	ctx := t.Context()
	f.checkout5KMonthly(t)
	f.session, f.payment, f.invoice = "complete", "paid", "paid"
	require.NoError(t, f.event(t, "evt_paid", "invoice.paid", "cus_1", false))
	f.subscription, f.invoice, f.autoAdvance = "canceled", "draft", true
	require.NoError(t, f.event(t, "evt_cancel", "customer.subscription.deleted", "cus_1", false))
	require.Error(t, f.deleteUser(ctx, "owner"))
	f.autoAdvance = false
	require.Error(t, f.deleteUser(ctx, "owner"), "the draft can still be finalized manually")
	f.invoice = "void"
	status, err := f.Status(ctx, "owner")
	require.NoError(t, err)
	require.True(t, status.Portal)
	require.True(t, status.Checkout)
	require.False(t, status.Pending)
	_, err = f.Portal(ctx, "owner")
	require.NoError(t, err)
	require.NoError(t, f.deleteUser(ctx, "owner"))
}

func TestStripeCanceledOpenDebt(t *testing.T) {
	for _, tc := range []struct{ kind, status string }{
		{"invoice.updated", "paid"},
		{"invoice.voided", "void"},
		{"invoice.marked_uncollectible", "uncollectible"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			f := newStripeFixture(t)
			ctx := t.Context()
			f.checkout5KMonthly(t)
			f.session, f.subscription = "complete", "canceled"
			require.NoError(t, f.event(t, "evt_cancel", "customer.subscription.deleted", "cus_1", false))
			require.Error(t, f.deleteUser(ctx, "owner"))
			_, err := f.Checkout(ctx, "owner", "5k-monthly")
			require.Error(t, err)
			f.invoice = tc.status
			require.NoError(t, f.event(t, "evt_settlement", tc.kind, "cus_1", false))
			var state entities.StripeBilling
			require.NoError(t, f.db.First(&state).Error)
			require.Empty(t, state.AttemptID)
			status, err := f.Status(ctx, "owner")
			require.NoError(t, err)
			require.False(t, status.Pending)
			require.True(t, status.Portal)
			require.NoError(t, f.deleteUser(ctx, "owner"))
		})
	}
}

func TestStripeCanceledCollectionStopsBeforeNextWebhook(t *testing.T) {
	f := newStripeFixture(t)
	ctx := t.Context()
	f.checkout5KMonthly(t)
	f.session, f.subscription, f.autoAdvance = "complete", "canceled", true
	require.NoError(t, f.event(t, "evt_cancel", "customer.subscription.deleted", "cus_1", false))
	require.Error(t, f.deleteUser(ctx, "owner"))
	f.autoAdvance = false
	status, err := f.Status(ctx, "owner")
	require.NoError(t, err)
	require.True(t, status.Pending)
	require.False(t, status.Checkout)
	f.invoice = "paid"
	status, err = f.Status(ctx, "owner")
	require.NoError(t, err)
	require.False(t, status.Pending)
	f.checkout5KMonthly(t)
	require.Equal(t, 1, f.customers)
}

func TestStripeCancellationPersistsOnLookupFailure(t *testing.T) {
	f := newStripeFixture(t)
	ctx := t.Context()
	f.checkout5KMonthly(t)
	f.session, f.invoice, f.payment = "complete", "paid", "paid"
	require.NoError(t, f.event(t, "evt_paid", "invoice.paid", "cus_1", false))
	require.Equal(t, entities.SubscriptionName5KMonthly, f.user(t).SubscriptionName)
	f.subscription, f.failInvoiceLookup = "canceled", true
	require.Error(t, f.event(t, "evt_cancel", "customer.subscription.deleted", "cus_1", false))
	require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)
	var state entities.StripeBilling
	require.NoError(t, f.db.First(&state).Error)
	require.True(t, state.Pending)
	require.Equal(t, "sub_1", state.SubscriptionID)
	require.Error(t, f.deleteUser(ctx, "owner"))
	f.failInvoiceLookup = false
	require.NoError(t, f.event(t, "evt_cancel", "customer.subscription.deleted", "cus_1", false))
	f.checkout5KMonthly(t)
}

func TestStripeEarlierInvoiceBlocksReleaseAndDeletion(t *testing.T) {
	f := newStripeFixture(t)
	ctx := t.Context()
	f.checkout5KMonthly(t)
	f.session, f.subscription, f.invoice, f.earlierOpen = "complete", "canceled", "paid", true
	require.NoError(t, f.event(t, "evt_terminated", "customer.subscription.deleted", "cus_1", false))
	status, err := f.Status(ctx, "owner")
	require.NoError(t, err)
	require.True(t, status.Pending)
	_, err = f.Checkout(ctx, "owner", "5k-monthly")
	require.Error(t, err)
	require.Error(t, f.deleteUser(ctx, "owner"))
	f.earlierOpen = false
	require.NoError(t, f.deleteUser(ctx, "owner"))
}

func TestStripeRejectedPriceReleasesAttempt(t *testing.T) {
	for _, param := range []string{"line_items[0][price]", "line_items", "managed_payments[enabled]"} {
		t.Run(param, func(t *testing.T) {
			f := newStripeFixture(t)
			f.rejectedParam = param
			_, err := f.Checkout(t.Context(), "owner", "5k-monthly")
			require.Error(t, err)
			if param == "managed_payments[enabled]" {
				require.ErrorContains(t, err, "Managed Payments")
			}
			f.rejectedParam, f.price = "", "price_3"
			url, err := f.Checkout(t.Context(), "owner", "10k-monthly")
			require.NoError(t, err)
			require.NotEmpty(t, url)
			require.Equal(t, 1, f.customers)
			require.Len(t, f.keys, 2)
			require.NotEqual(t, f.keys[0], f.keys[1])
		})
	}
}

func TestStripeLostCompletedSession(t *testing.T) {
	for _, retry := range []bool{false, true} {
		t.Run(fmt.Sprint("retry=", retry), func(t *testing.T) {
			f := newStripeFixture(t)
			f.failCheckout = true
			_, err := f.Checkout(t.Context(), "owner", "5k-monthly")
			require.Error(t, err)
			f.failCheckout, f.replayComplete, f.payment, f.invoice = false, true, "paid", "paid"
			if retry {
				_, err = f.Checkout(t.Context(), "owner", "5k-monthly")
				require.Error(t, err)
				status, err := f.Status(t.Context(), "owner")
				require.NoError(t, err)
				require.True(t, status.Pending)
				require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)
			}
			require.NoError(t, f.event(t, "evt_completed", "checkout.session.completed", "cus_1", false))
			require.Equal(t, entities.SubscriptionName5KMonthly, f.user(t).SubscriptionName)
			require.Len(t, f.keys, 2)
			require.Equal(t, f.keys[0], f.keys[1])
		})
	}
}

func TestStripeLegacyPlanNames(t *testing.T) {
	f := newStripeFixture(t)
	for _, tc := range []struct {
		old, plan, price string
		limit            uint
	}{
		{"pro-monthly", "5k-monthly", "price_1", 5000},
		{"pro-yearly", "5k-yearly", "price_2", 5000},
		{"ultra-monthly", "10k-monthly", "price_3", 10000},
		{"ultra-yearly", "10k-yearly", "price_4", 10000},
	} {
		t.Run(tc.plan, func(t *testing.T) {
			legacy := entities.SubscriptionName(tc.old)
			plan := entities.SubscriptionName(tc.plan)
			require.Equal(t, tc.limit, legacy.Limit())
			require.Equal(t, tc.limit, plan.Limit())
			require.Equal(t, tc.price, f.prices[plan])
			require.Equal(t, tc.old, string(f.planForSubscription(tc.price, legacy)))
			require.Equal(t, tc.plan, string(f.planForSubscription(tc.price, plan)))
		})
	}
}

func TestStripeExistingSubscriptionKeepsOriginalNamesOnRecovery(t *testing.T) {
	f := newStripeFixture(t)
	f.checkout5KMonthly(t)
	// This checkout predates the quota-based names.
	require.NoError(t, f.db.Model(&entities.StripeBilling{}).Where("user_id = ?", "owner").Update("plan", "pro-monthly").Error)
	f.session, f.invoice = "complete", "paid"
	require.NoError(t, f.event(t, "evt_existing", "invoice.paid", "cus_1", false))
	require.Equal(t, entities.SubscriptionNameProMonthly, f.user(t).SubscriptionName)
	f.subscription, f.invoice = "unpaid", "open"
	require.NoError(t, f.event(t, "evt_unpaid", "invoice.payment_failed", "cus_1", false))
	require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)
	f.subscription, f.invoice, f.price, f.invoicePrice = "active", "paid", "price_3", "price_3"
	require.NoError(t, f.event(t, "evt_recovery", "invoice.paid", "cus_1", false))
	require.Equal(t, entities.SubscriptionNameUltraMonthly, f.user(t).SubscriptionName)
}

func TestStripeCheckout(t *testing.T) {
	f := newStripeFixture(t)
	ctx := t.Context()
	for _, plan := range []entities.SubscriptionName{"free", "pro-lifetime", "50k-yearly", "price_1"} {
		_, err := f.Checkout(ctx, "owner", plan)
		require.Error(t, err)
	}
	_, err := f.Portal(ctx, "owner")
	require.Error(t, err)
	for i, plan := range []entities.SubscriptionName{"5k-monthly", "5k-yearly", "10k-monthly", "10k-yearly", "20k-monthly", "20k-yearly", "50k-monthly", "100k-monthly", "200k-monthly"} {
		f.price = fmt.Sprintf("price_%d", i+1)
		first, err := f.Checkout(ctx, "owner", plan)
		require.NoError(t, err)
		retry, err := f.Checkout(ctx, "owner", plan)
		require.NoError(t, err)
		require.Equal(t, first, retry)
		require.Equal(t, fmt.Sprintf("https://checkout.stripe.com/%d", i+1), first)
		require.Equal(t, i, f.expirations)
	}
	require.Equal(t, 1, f.customers)
	require.NotEqual(t, f.keys[0], f.keys[1])
	require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)
}

func TestStripeCheckoutLostResponseAndConcurrentRetry(t *testing.T) {
	f := newStripeFixture(t)
	f.failCheckout = true
	_, err := f.Checkout(t.Context(), "owner", "5k-monthly")
	require.Error(t, err)
	f.failCheckout = false
	checkStripeConcurrentRetry(t, f)
	require.Len(t, f.keys, 2)
	require.Equal(t, f.keys[0], f.keys[1])
	require.Equal(t, 1, f.customers, "a failed session request must not lose the customer association")
}

func checkStripeConcurrentRetry(t *testing.T, f *stripeFixture) {
	t.Helper()
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			url, err := f.Checkout(t.Context(), "owner", "5k-monthly")
			assert.NoError(t, err)
			assert.Equal(t, "https://checkout.stripe.com/1", url)
		})
	}
	wg.Wait()
}

func TestStripePostgresConcurrency(t *testing.T) {
	dsn := os.Getenv("TEST_STRIPE_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("requires an isolated PostgreSQL test database")
	}
	db, err := gorm.Open(postgres.Open(dsn))
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, pool.Close()) })
	f := stripeFixtureDB(t, db)
	defer db.Where("id = ?", "owner").Delete(&entities.User{})
	defer db.Where("user_id = ?", "owner").Delete(&entities.StripeBilling{})
	checkStripeConcurrentRetry(t, f)
	require.Equal(t, 1, f.customers)
	require.Equal(t, 1, f.checkouts)
}

func TestStripePendingBeforeWebhook(t *testing.T) {
	f := newStripeFixture(t)
	ctx := t.Context()
	f.checkout5KMonthly(t)
	f.session, f.invoice, f.payment = "complete", "paid", "paid"
	status, err := f.Status(ctx, "owner")
	require.NoError(t, err)
	require.True(t, status.Pending)
	require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)
	_, err = f.Checkout(ctx, "owner", "5k-yearly")
	require.Error(t, err)
	require.Equal(t, 1, f.checkouts)
}

func TestStripeWrongInitialPrice(t *testing.T) {
	for name, lines := range map[string]string{
		"missing":   `null`,
		"upsell":    `{"data":[{"quantity":1,"price":{"id":"price_9"}}]}`,
		"unknown":   `{"data":[{"quantity":1,"price":{"id":"price_unmapped"}}]}`,
		"quantity":  `{"data":[{"quantity":2,"price":{"id":"price_1"}}]}`,
		"live":      `{"data":[{"quantity":1,"price":{"id":"price_1","livemode":true}}]}`,
		"truncated": `{"has_more":true,"data":[{"quantity":1,"price":{"id":"price_1"}}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newStripeFixture(t)
			f.checkout5KMonthly(t)
			f.session, f.invoice, f.payment, f.checkoutLines = "complete", "paid", "paid", lines
			require.Error(t, f.event(t, "evt_mismatch", "invoice.paid", "cus_1", false))
			require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)
		})
	}
}

func TestStripePlanChangedBeforeFirstDelivery(t *testing.T) {
	f := newStripeFixture(t)
	f.checkout5KMonthly(t)
	f.session, f.invoice, f.payment = "complete", "paid", "paid"
	f.price, f.invoicePrice = "price_unknown", "price_unknown"
	require.Error(t, f.event(t, "evt_mismatch", "invoice.paid", "cus_1", false))
	require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)
	f.price, f.invoicePrice = "price_3", "price_3"
	require.NoError(t, f.event(t, "evt_changed", "invoice.paid", "cus_1", false))
	require.Equal(t, entities.SubscriptionName10KMonthly, f.user(t).SubscriptionName)
}

func TestStripeEvent(t *testing.T) {
	f := newStripeFixture(t)
	usage := entities.BillingUsage{
		ID: uuid.New(), UserID: "owner", SentMessages: 120,
		StartTimestamp: time.Now().UTC().Truncate(time.Second),
		EndTimestamp:   time.Now().UTC().Add(24 * time.Hour).Truncate(time.Second),
	}
	require.NoError(t, f.db.Create(&usage).Error)
	f.checkout5KMonthly(t)
	f.checkPendingCheckoutEvents(t)
	f.checkPaymentRetry(t, usage)
	f.checkCancellationEvents(t)
}

func (f *stripeFixture) checkPendingCheckoutEvents(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	f.session = "complete"
	require.ErrorIs(t, f.Event(ctx, []byte(fmt.Sprintf(`{"id":"evt_unsigned","object":"event","type":"charge.refunded","api_version":%q,"data":{"object":{}}}`, stripe.APIVersion)), "bad"), ErrStripeEvent)
	require.NoError(t, f.event(t, "evt_refund", "charge.refunded", "cus_1", false))
	require.Error(t, f.event(t, "evt_live", "invoice.paid", "cus_1", true))
	require.NoError(t, f.event(t, "evt_other", "invoice.paid", "cus_other", false))
	require.NoError(t, f.event(t, "evt_pending", "checkout.session.completed", "cus_1", false))
	status, err := f.Status(ctx, "owner")
	require.NoError(t, err)
	require.True(t, status.Pending)
	require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)
	_, err = f.Checkout(ctx, "owner", "5k-monthly")
	require.Error(t, err)
}

func (f *stripeFixture) checkPaymentRetry(t *testing.T, usage entities.BillingUsage) {
	t.Helper()
	f.invoice, f.payment = "paid", "paid"
	f.failFetch = true
	require.Error(t, f.event(t, "evt_paid", "checkout.session.async_payment_succeeded", "cus_1", false))
	f.failFetch = false
	require.NoError(t, f.event(t, "evt_paid", "checkout.session.async_payment_succeeded", "cus_1", false))
	user := f.user(t)
	require.Equal(t, entities.SubscriptionName5KMonthly, user.SubscriptionName)
	require.Equal(t, int64(2000000000), user.SubscriptionRenewsAt.Unix())
	var current entities.BillingUsage
	require.NoError(t, f.db.First(&current).Error)
	require.Equal(t, usage.SentMessages, current.SentMessages)
	require.True(t, usage.StartTimestamp.Equal(current.StartTimestamp))
	require.True(t, usage.EndTimestamp.Equal(current.EndTimestamp))
	f.failFetch = true
	require.NoError(t, f.event(t, "evt_paid", "checkout.session.async_payment_succeeded", "cus_1", false))
	f.failFetch = false
}

func (f *stripeFixture) checkCancellationEvents(t *testing.T) {
	t.Helper()
	f.cancel = true
	require.NoError(t, f.event(t, "evt_cancel", "customer.subscription.updated", "cus_1", false))
	require.NotNil(t, f.user(t).SubscriptionEndsAt)
	require.Nil(t, f.user(t).SubscriptionRenewsAt)
	require.Equal(t, "cancelled", *f.user(t).SubscriptionStatus)
	require.Equal(t, entities.SubscriptionName5KMonthly, f.user(t).SubscriptionName)
	f.cancel = false
	require.NoError(t, f.event(t, "evt_resume", "customer.subscription.updated", "cus_1", false))
	require.NotNil(t, f.user(t).SubscriptionRenewsAt)
	require.Equal(t, "active", *f.user(t).SubscriptionStatus)
	f.subscription = "canceled"
	require.NoError(t, f.event(t, "evt_deleted", "customer.subscription.deleted", "cus_1", false))
	f.subscription = "active"
	require.NoError(t, f.event(t, "evt_old", "invoice.paid", "cus_1", false))
	require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)
}

func TestStripeUnpaidUpgrade(t *testing.T) {
	f := newStripeFixture(t)
	f.checkout5KMonthly(t)
	f.session, f.payment, f.invoice = "complete", "paid", "paid"
	require.NoError(t, f.event(t, "evt_created", "customer.subscription.created", "cus_1", false))
	f.price = "price_3"
	require.NoError(t, f.event(t, "evt_previous_invoice", "customer.subscription.updated", "cus_1", false))
	require.Equal(t, entities.SubscriptionName5KMonthly, f.user(t).SubscriptionName)
	f.invoicePrice, f.subscription, f.invoice = "price_3", "past_due", "open"
	require.NoError(t, f.event(t, "evt_failed", "invoice.payment_failed", "cus_1", false))
	require.Equal(t, entities.SubscriptionName5KMonthly, f.user(t).SubscriptionName)
	f.subscription, f.invoice = "active", "paid"
	require.NoError(t, f.event(t, "evt_paid", "invoice.paid", "cus_1", false))
	require.Equal(t, entities.SubscriptionName10KMonthly, f.user(t).SubscriptionName)
	f.price = "price_unknown"
	require.Error(t, f.event(t, "evt_unknown", "customer.subscription.updated", "cus_1", false))
	require.Equal(t, entities.SubscriptionName10KMonthly, f.user(t).SubscriptionName)
	f.price, f.owner = "price_3", "other"
	require.Error(t, f.event(t, "evt_mismatch", "customer.subscription.updated", "cus_1", false))
	f.owner, f.subscription, f.invoice = "owner", "unpaid", "open"
	require.NoError(t, f.event(t, "evt_unpaid", "invoice.payment_failed", "cus_1", false))
	require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)
	f.checkUnpaidPortalAccess(t)
	f.subscription, f.invoice = "active", "paid"
	require.NoError(t, f.event(t, "evt_recovery", "invoice.paid", "cus_1", false))
	require.Equal(t, entities.SubscriptionName10KMonthly, f.user(t).SubscriptionName)
}

func (f *stripeFixture) checkUnpaidPortalAccess(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	status, err := f.Status(ctx, "owner")
	require.NoError(t, err)
	require.True(t, status.Portal)
	require.False(t, status.Checkout)
	url, err := f.Portal(ctx, "owner")
	require.NoError(t, err)
	require.Equal(t, "https://billing.stripe.com/session", url)
	require.NoError(t, f.db.Create(&entities.User{ID: "other", Email: "test@example.org", APIKey: "other", SubscriptionName: "free"}).Error)
	_, err = f.Portal(ctx, "other")
	require.Error(t, err)
}

func TestStripeDeletion(t *testing.T) {
	f := newStripeFixture(t)
	ctx := t.Context()
	f.checkout5KMonthly(t)
	f.session = "complete"
	logger := &testLogger{}
	users := &UserService{stripe: f.StripeService, logger: logger, tracer: telemetry.NewOtelLogger("test", logger), repository: repositories.NewGormUserRepository(logger, telemetry.NewOtelLogger("test", logger), nil, f.db)}
	require.ErrorContains(t, users.Delete(ctx, "test", "owner"), "billing is in progress")
	require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)
	require.NoError(t, f.event(t, "evt_pending", "checkout.session.completed", "cus_1", false))
	require.Error(t, users.Delete(ctx, "test", "owner"))
	f.subscription, f.invoice = "canceled", "void"
	require.NoError(t, f.event(t, "evt_failed", "checkout.session.async_payment_failed", "cus_1", false))
	require.NoError(t, f.deleteUser(ctx, "owner"))
	require.True(t, f.db.Find(&entities.User{}).RowsAffected == 0)

	open := newStripeFixture(t)
	open.checkout5KMonthly(t)
	require.NoError(t, open.deleteUser(ctx, "owner"))
	require.Equal(t, 1, open.expirations)
}

func TestStripeProfileEditPreservesConcurrentPurchase(t *testing.T) {
	f := newStripeFixture(t)
	ctx := t.Context()
	stale := f.user(t)
	f.checkout5KMonthly(t)
	f.session, f.invoice, f.payment = "complete", "paid", "paid"
	require.NoError(t, f.event(t, "evt_paid", "invoice.paid", "cus_1", false))

	users := &UserService{stripe: f.StripeService}
	require.NoError(t, users.updateProfile(ctx, &stale, func(user *entities.User) {
		user.Timezone = "Europe/Paris"
	}))
	for _, user := range []entities.User{stale, f.user(t)} {
		require.Equal(t, "Europe/Paris", user.Timezone)
		require.Equal(t, entities.SubscriptionName5KMonthly, user.SubscriptionName)
		require.Equal(t, "sub_1", *user.SubscriptionID)
		require.Equal(t, int64(2000000000), user.SubscriptionRenewsAt.Unix())
	}
}

func TestStripeProviderReservation(t *testing.T) {
	f := newStripeFixture(t)
	ctx := t.Context()
	logger := &testLogger{}
	tracer := telemetry.NewOtelLogger("test", logger)
	users := &UserService{stripe: f.StripeService, logger: logger, tracer: tracer, repository: repositories.NewGormUserRepository(logger, tracer, nil, f.db)}
	f.checkout5KMonthly(t)
	require.ErrorIs(t, users.StartSubscription(ctx, &events.UserSubscriptionCreatedPayload{UserID: "owner", SubscriptionName: "ultra-yearly", SubscriptionID: "123"}), ErrStripePending)
	require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)
	f.session, f.subscription = "complete", "incomplete"
	require.NoError(t, f.event(t, "evt_failure", "checkout.session.async_payment_failed", "cus_1", false))
	require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)
	require.Error(t, users.Delete(ctx, "test", "owner"))
	f.subscription, f.invoice = "incomplete_expired", "void"
	require.NoError(t, f.event(t, "evt_expired", "customer.subscription.updated", "cus_1", false))
	require.NoError(t, users.StartSubscription(ctx, &events.UserSubscriptionCreatedPayload{UserID: "owner", SubscriptionName: "ultra-yearly", SubscriptionID: "123"}))
	require.Equal(t, entities.SubscriptionNameUltraYearly, f.user(t).SubscriptionName)
	_, err := f.Checkout(ctx, "owner", "5k-monthly")
	require.Error(t, err)
	_, err = f.Portal(ctx, "owner")
	require.Error(t, err)
	require.NoError(t, f.event(t, "evt_late", "invoice.paid", "cus_1", false))
	require.Equal(t, entities.SubscriptionNameUltraYearly, f.user(t).SubscriptionName)
}

func TestStripeLemonCreationWaitsForReservation(t *testing.T) {
	f := newStripeFixture(t)
	ctx := t.Context()
	status := "active"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.True(t, strings.HasSuffix(r.URL.Path, "/subscriptions/158"))
		w.Header().Set("Content-Type", "application/vnd.api+json")
		_, _ = fmt.Fprintf(w, `{"data":{"id":"158","type":"subscriptions","attributes":{"variant_name":"Pro monthly","status":%q,"renews_at":"2035-03-20T00:00:00Z","ends_at":"2035-03-20T00:00:00Z"}}}`, status)
	}))
	t.Cleanup(server.Close)
	users := &UserService{stripe: f.StripeService, tracer: f.tracer, lemonsqueezyClient: lemonsqueezy.New(lemonsqueezy.WithBaseURL(server.URL), lemonsqueezy.WithAPIKey("fixture"))}
	lemon := NewLemonsqueezyService(&testLogger{}, f.tracer, nil, nil, users)
	var request lemonsqueezy.WebhookRequestSubscription
	require.NoError(t, json.Unmarshal([]byte(`{"meta":{"custom_data":{"user_id":"owner"}},"data":{"id":"158","attributes":{"variant_name":"Pro monthly","status":"active"}}}`), &request))
	f.checkout5KMonthly(t)
	f.session = "complete"
	require.ErrorIs(t, lemon.HandleSubscriptionCreatedEvent(ctx, "/lemonsqueezy/event", &request), ErrStripePending)
	require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)
	f.subscription, f.invoice = "incomplete_expired", "void"
	require.NoError(t, f.event(t, "evt_failed", "customer.subscription.deleted", "cus_1", false))
	status = "cancelled"
	require.NoError(t, lemon.HandleSubscriptionCreatedEvent(ctx, "/lemonsqueezy/event", &request))
	current := f.user(t)
	require.Equal(t, "158", *current.SubscriptionID)
	require.Nil(t, current.SubscriptionRenewsAt)
	require.NotNil(t, current.SubscriptionEndsAt)
	require.NoError(t, users.ExpireSubscription(ctx, &events.UserSubscriptionExpiredPayload{UserID: "owner", SubscriptionID: "158"}))
	status = "expired"
	require.NoError(t, lemon.HandleSubscriptionCreatedEvent(ctx, "/lemonsqueezy/event", &request))
	require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)
	require.NoError(t, users.StartSubscription(ctx, &events.UserSubscriptionCreatedPayload{UserID: "owner", SubscriptionID: "159", SubscriptionName: "ultra-monthly"}))
	status = "active"
	require.NoError(t, lemon.HandleSubscriptionCreatedEvent(ctx, "/lemonsqueezy/event", &request))
	require.Equal(t, "159", *f.user(t).SubscriptionID)
}

func TestStripeIgnoresStaleLemonEvents(t *testing.T) {
	id := "sub_stripe"
	repo := &notificationUserRepository{user: entities.User{
		ID: "owner", SubscriptionName: entities.SubscriptionName5KMonthly, SubscriptionID: &id,
	}}
	logger := &testLogger{}
	users := &UserService{repository: repo, logger: logger, tracer: telemetry.NewOtelLogger("test", logger)}
	ctx := t.Context()
	require.NoError(t, users.ExpireSubscription(ctx, &events.UserSubscriptionExpiredPayload{UserID: "owner", SubscriptionID: "123"}))
	require.Equal(t, entities.SubscriptionName5KMonthly, repo.user.SubscriptionName)
	require.NoError(t, users.StartSubscription(ctx, &events.UserSubscriptionCreatedPayload{UserID: "owner", SubscriptionID: "123"}))
	require.NoError(t, users.CancelSubscription(ctx, &events.UserSubscriptionCancelledPayload{UserID: "owner", SubscriptionID: "123"}))
	require.NoError(t, users.UpdateSubscription(ctx, &events.UserSubscriptionUpdatedPayload{UserID: "owner", SubscriptionID: "123", SubscriptionStatus: "active"}))
	require.Equal(t, "sub_stripe", *repo.user.SubscriptionID)
	_, err := users.GetSubscriptionUpdateURL(ctx, "owner")
	require.Error(t, err)
	require.Error(t, users.InitiateSubscriptionCancel(ctx, "owner"))
	invoices, err := users.GetSubscriptionPayments(ctx, "owner")
	require.NoError(t, err)
	require.Empty(t, invoices)
	_, err = users.GenerateReceipt(ctx, &UserInvoiceGenerateParams{UserID: "owner", SubscriptionInvoiceID: "in_stripe"})
	require.Error(t, err)
}
