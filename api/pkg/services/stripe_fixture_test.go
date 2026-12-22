package services

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/NdoleStudio/httpsms/pkg/repositories"
	"github.com/NdoleStudio/httpsms/pkg/telemetry"
	"github.com/ncruces/go-sqlite3/gormlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stripe/stripe-go/v87"
	"github.com/stripe/stripe-go/v87/webhook"
	"gorm.io/gorm"
)

const stripePrices = `{"5k-monthly":"price_1","5k-yearly":"price_2","10k-monthly":"price_3","10k-yearly":"price_4","20k-monthly":"price_5","20k-yearly":"price_6","50k-monthly":"price_7","100k-monthly":"price_8","200k-monthly":"price_9"}`

func stripeTestConfig() StripeConfig {
	return StripeConfig{
		Environment:   "local",
		Mode:          StripeModeSandbox,
		SecretKey:     "sk_test_fixture",
		WebhookSecret: "whsec_fixture",
		WebURL:        "http://localhost:3000",
		PriceIDs:      stripePrices,
	}
}

type stripeFixture struct {
	*StripeService
	db                                                                  *gorm.DB
	live                                                                bool
	webURL                                                              string
	session, payment, subscription, invoice, price, invoicePrice, owner string
	cancel, failCheckout, failFetch                                     bool
	cancelAt                                                            int64
	replayComplete, autoAdvance, failInvoiceLookup                      bool
	earlierDraft, failCustomer                                          bool
	rejectCustomer                                                      bool
	customerKeys                                                        []string
	customerAttempt                                                     string
	customerPages                                                       []string
	customerLookups                                                     int
	customerDeleted, failCustomerDelete                                 bool
	rejectedParam                                                       string
	earlierOpen                                                         bool
	finalizingDraft                                                     bool
	paginated, discountedHistory, extraItem                             bool
	discountedSubtotal                                                  int
	anchor                                                              int64
	checkoutLines                                                       string
	checkoutReference                                                   string
	checkoutPages                                                       []string
	checkoutLookups                                                     int
	paidHistory                                                         []string
	paidInvoices                                                        []string
	paidStart, paidEnd                                                  int64
	prorationStart                                                      int64
	discountedInvoiceID                                                 string
	latestInvoice                                                       string
	checkouts, expirations, customers                                   int
	keys                                                                []string
	migrated                                                            bool
	onClaim                                                             func()
	otherSubscription                                                   string
}

func newStripeFixture(t *testing.T) *stripeFixture {
	t.Helper()
	return newStripeFixtureWithConfig(t, stripeTestConfig())
}

func newStripeFixtureWithConfig(t *testing.T, config StripeConfig) *stripeFixture {
	t.Helper()
	db, err := gorm.Open(gormlite.Open(":memory:"))
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	pool.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, pool.Close()) })
	return stripeFixtureDB(t, db, config)
}

func stripeFixtureDB(t *testing.T, db *gorm.DB, config StripeConfig) *stripeFixture {
	t.Helper()
	require.NoError(t, db.AutoMigrate(&entities.User{}, &entities.StripeBilling{}, &entities.StripeEvent{}, &entities.BillingUsage{}))
	require.NoError(t, db.Create(&entities.User{ID: "owner", SubscriptionName: "free", Email: "test@example.org", APIKey: "test"}).Error)
	logger := &testLogger{}
	tracer := telemetry.NewOtelLogger("test", logger)
	f := &stripeFixture{
		db: db, owner: "owner", webURL: config.WebURL, live: config.Mode == StripeModeLive,
		session: "open", payment: "unpaid", subscription: "active", invoice: "open",
		price: "price_1", invoicePrice: "price_1",
	}
	server := httptest.NewServer(f.handler(t))
	t.Cleanup(server.Close)
	repo := repositories.NewStripeBillingRepository(logger, tracer, db)
	service, err := newStripeService(logger, tracer, repo, config, &stripe.BackendConfig{
		URL: stripe.String(server.URL), MaxNetworkRetries: stripe.Int64(0), LeveledLogger: &stripe.LeveledLogger{Level: stripe.LevelNull},
	})
	require.NoError(t, err)
	f.StripeService = service
	return f
}

func (f *stripeFixture) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		assert.NoError(t, r.ParseForm())
		switch r.Method + " " + r.URL.Path {
		case "POST /v1/customers":
			f.createCustomer(t, w, r)
		case "GET /v1/customers":
			f.listCustomers(t, w, r)
		case "GET /v1/customers/cus_1", "DELETE /v1/customers/cus_1":
			f.handleCustomerDeletion(t, w, r)
		case "POST /v1/customers/cus_1":
			assert.NotEmpty(t, r.Form.Get("metadata[attempt_id]"))
			f.owner = r.Form.Get("metadata[user_id]")
			if f.onClaim != nil {
				f.onClaim()
			}
			_, _ = fmt.Fprintf(w, `{"id":"cus_1","livemode":%t,"metadata":{"user_id":%q}}`, f.live, f.owner)
		case "POST /v1/checkout/sessions":
			f.createSession(t, w, r)
		case "GET /v1/checkout/sessions":
			f.listSessions(t, w, r)
		case fmt.Sprintf("GET /v1/checkout/sessions/cs_%d", f.checkouts):
			f.getSession(t, w, r)
		case fmt.Sprintf("POST /v1/checkout/sessions/cs_%d/expire", f.checkouts):
			f.expireSession(t, w)
		case "GET /v1/subscriptions":
			assert.Equal(t, "cus_1", r.Form.Get("customer"))
			if f.migrated {
				_, _ = fmt.Fprintf(w, `{"object":"list","data":[{"id":"sub_1","status":%q}%s]}`, f.subscription, f.otherSubscription)
				return
			}
			_, _ = fmt.Fprint(w, `{"object":"list","data":[]}`)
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
	f.customerKeys = append(f.customerKeys, r.Header.Get("Idempotency-Key"))
	f.customerAttempt = r.Form.Get("metadata[attempt_id]")
	assert.NotEmpty(t, r.Header.Get("Idempotency-Key"))
	assert.Equal(t, "owner", r.Form.Get("metadata[user_id]"))
	if f.rejectCustomer {
		http.Error(w, `{"error":{"type":"invalid_request_error","param":"email","message":"invalid email"}}`, http.StatusBadRequest)
		return
	}
	if f.failCustomer {
		w.Header().Set("Request-Id", "req_customer")
		http.Error(w, `{"error":{"type":"api_error","message":"private fixture data","code":"rate_limit"}}`, http.StatusServiceUnavailable)
		return
	}
	_, _ = fmt.Fprintf(w, `{"id":"cus_1","livemode":%t,"metadata":{"user_id":"owner","attempt_id":%q}}`, f.live, f.customerAttempt)
}

func (f *stripeFixture) listCustomers(t *testing.T, w http.ResponseWriter, r *http.Request) {
	f.customerLookups++
	writeStripePage(t, w, r, f.customerPages, "cus_other")
}

func (f *stripeFixture) handleCustomerDeletion(t *testing.T, w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodDelete {
		assert.False(t, f.customerDeleted, "do not repeat a confirmed Stripe deletion")
		if f.failCustomerDelete {
			http.Error(w, `{"error":{"type":"api_error","message":"delete failed"}}`, http.StatusServiceUnavailable)
			return
		}
		f.customerDeleted = true
	}
	if f.customerDeleted {
		_, _ = fmt.Fprint(w, `{"object":"customer","id":"cus_1","deleted":true}`)
		return
	}
	_, _ = fmt.Fprintf(w, `{"object":"customer","id":"cus_1","livemode":%t,"metadata":{"user_id":%q}}`, f.live, f.owner)
}

func (f *stripeFixture) createSession(t *testing.T, w http.ResponseWriter, r *http.Request) {
	key := r.Header.Get("Idempotency-Key")
	assert.NotEmpty(t, key)
	f.keys = append(f.keys, key)
	f.checkoutReference = r.Form.Get("client_reference_id")
	assert.Equal(t, "cus_1", r.Form.Get("customer"))
	assert.Equal(t, "subscription", r.Form.Get("mode"))
	assert.Equal(t, "true", r.Form.Get("managed_payments[enabled]"))
	assert.Equal(t, "true", r.Form.Get("allow_promotion_codes"))
	assert.Equal(t, "owner", r.Form.Get("metadata[user_id]"))
	assert.Equal(t, "owner", r.Form.Get("subscription_data[metadata][user_id]"))
	assert.Equal(t, "1", r.Form.Get("line_items[0][quantity]"))
	assert.Equal(t, f.price, r.Form.Get("line_items[0][price]"))
	assert.Equal(t, f.webURL+"/billing?stripe=success", r.Form.Get("success_url"))
	assert.Equal(t, f.webURL+"/billing?stripe=cancel", r.Form.Get("cancel_url"))

	if f.failCheckout {
		http.Error(w, `{"error":{"message":"lost response"}}`, http.StatusInternalServerError)
		return
	}
	if f.rejectedParam != "" {
		http.Error(w, fmt.Sprintf(`{"error":{"message":"Invalid checkout parameter","type":"invalid_request_error","param":%q}}`, f.rejectedParam), http.StatusBadRequest)
		return
	}
	f.checkoutLines = fmt.Sprintf(`{"data":[{"quantity":1,"price":{"id":%q,"livemode":%t}}]}`, r.Form.Get("line_items[0][price]"), f.live)
	if f.replayComplete {
		f.checkouts, f.session = 1, "complete"
	} else {
		f.checkouts++
		f.session = "open"
	}
	f.writeSession(w)
}

func (f *stripeFixture) listSessions(t *testing.T, w http.ResponseWriter, r *http.Request) {
	f.checkoutLookups++
	assert.Equal(t, "cus_1", r.Form.Get("customer"))
	writeStripePage(t, w, r, f.checkoutPages, "cs_other")
}

func writeStripePage(t *testing.T, w http.ResponseWriter, r *http.Request, pages []string, firstID string) {
	t.Helper()
	page := 0
	if cursor := r.Form.Get("starting_after"); cursor != "" {
		assert.Equal(t, firstID, cursor)
		page = 1
	}
	if len(pages) == 0 {
		_, _ = fmt.Fprint(w, `{"object":"list","data":[],"has_more":false}`)
		return
	}
	if page >= len(pages) || pages[page] == "error" {
		http.Error(w, `{"error":{"message":"lookup failed"}}`, http.StatusServiceUnavailable)
		return
	}
	_, _ = fmt.Fprintf(w, `{"object":"list","data":[%s],"has_more":%t}`, pages[page], page+1 < len(pages))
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
	_, _ = fmt.Fprintf(w, `{"id":"cs_%d","livemode":%t,"client_reference_id":%q,"mode":"subscription","customer":"cus_1","status":%q,"payment_status":%q,"subscription":%s,"metadata":{"user_id":"owner"},"url":"https://checkout.stripe.com/%d","line_items":%s}`, f.checkouts, f.live, f.checkoutReference, f.session, f.payment, sub, f.checkouts, f.checkoutLines)
}

func (f *stripeFixture) createPortalSession(t *testing.T, w http.ResponseWriter, r *http.Request) {
	assert.Equal(t, "cus_1", r.Form.Get("customer"))
	assert.Equal(t, f.webURL+"/billing?stripe=portal", r.Form.Get("return_url"))
	assert.NotEmpty(t, r.Header.Get("Idempotency-Key"))
	_, _ = fmt.Fprintf(w, `{"customer":"cus_1","livemode":%t,"url":"https://billing.stripe.com/session"}`, f.live)
}

func (f *stripeFixture) getSubscription(t *testing.T, w http.ResponseWriter, r *http.Request) {
	if f.failFetch {
		http.Error(w, `{"error":{"message":"retry"}}`, http.StatusServiceUnavailable)
		return
	}
	assert.Contains(t, r.URL.RawQuery, "latest_invoice")
	if f.migrated {
		// Migrated subscriptions have their own price and no httpSMS metadata.
		_, _ = fmt.Fprintf(w, `{"id":"sub_1","livemode":%t,"customer":"cus_1","metadata":{},"status":%q,"cancel_at_period_end":%t,"billing_cycle_anchor":%d,
			"items":{"data":[{"quantity":1,"price":{"id":%q,"livemode":%t},"current_period_start":1990000000,"current_period_end":2000000000}]},
			"latest_invoice":%s}`, f.live, f.subscription, f.cancel, f.anchor, f.price, f.live, f.latestInvoice)
		return
	}
	if f.latestInvoice != "" {
		_, _ = fmt.Fprintf(w, `{"id":"sub_1","customer":"cus_1","metadata":{"user_id":"owner"},"status":%q,"billing_cycle_anchor":%d,
			"items":{"data":[{"quantity":1,"price":{"id":%q},"current_period_end":2000000000}]},
			"latest_invoice":%s}`, f.subscription, f.anchor, f.price, f.latestInvoice)
		return
	}
	if f.discountedInvoiceID != "" {
		f.writeDiscountedChange(w)
		return
	}
	extra := ""
	if f.extraItem {
		extra = `,{"quantity":2,"price":{"id":"price_other"}}`
	}
	_, _ = fmt.Fprintf(w, `{"id":"sub_1","livemode":%t,"customer":"cus_1","metadata":{"user_id":%q},"status":%q,"cancel_at_period_end":%t,"cancel_at":%d,"billing_cycle_anchor":%d,
			"items":{"data":[{"quantity":1,"price":{"id":%q,"livemode":%t},"current_period_end":2000000000}%s]},
			"latest_invoice":{"id":"in_1","livemode":%t,"customer":"cus_1","status":%q,"auto_advance":%t,"parent":{"subscription_details":{"subscription":"sub_1"}},
			"lines":{"has_more":%t,"data":[{"id":"il_first","livemode":%t,"pricing":{"price_details":{"price":%q}},"quantity":1,"amount":1000}]}}}`,
		f.live, f.owner, f.subscription, f.cancel, f.cancelAt, f.anchor, f.price, f.live, extra, f.live, f.invoice, f.autoAdvance, f.paginated, f.live, f.invoicePrice)
}

func (f *stripeFixture) writeDiscountedChange(w http.ResponseWriter) {
	_, _ = fmt.Fprintf(w, `{"id":"sub_1","customer":"cus_1","metadata":{"user_id":"owner"},"status":"active",
		"items":{"data":[{"quantity":1,"price":{"id":%q},"current_period_end":2000000000}]},
		"latest_invoice":{"id":%q,"customer":"cus_1","status":"paid","parent":{"subscription_details":{"subscription":"sub_1"}},
		"lines":{"data":[
			{"amount":0,"subtotal":0,"quantity":1,"parent":{"subscription_item_details":{"subscription":"sub_1","proration":true}},"pricing":{"price_details":{"price":"price_3"}}},
			{"amount":0,"subtotal":0,"quantity":1,"parent":{"subscription_item_details":{"subscription":"sub_1","proration":true}},"pricing":{"price_details":{"price":"price_1"}}}
		]}}}`, f.price, f.discountedInvoiceID)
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
	if r.Form.Get("limit") == "10" {
		assert.Empty(t, r.Form.Get("subscription"))
		assert.Equal(t, "paid", r.Form.Get("status"))
	} else {
		assert.Equal(t, "sub_1", r.Form.Get("subscription"))
	}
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
	case len(f.paidInvoices) > 0:
		_, _ = fmt.Fprintf(w, `{"object":"list","data":[%s]}`, strings.Join(f.paidInvoices, ","))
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
	obj := map[string]any{"id": "sub_1", "customer": customer, "livemode": live}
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
