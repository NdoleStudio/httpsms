package services

import (
	"context"
	"errors"
	"time"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/NdoleStudio/stacktrace"
	"github.com/stripe/stripe-go/v87"
)

var errStripeCustomerTaken = errors.New("migrated Stripe customer is deleted or belongs to another account")

type stripeCustomers struct {
	client *stripe.Client
	live   bool
}

func (s stripeCustomers) bind(ctx context.Context, user *entities.User, b *entities.StripeBilling, plan entities.SubscriptionName) (checkoutStep, error) {
	if time.Since(b.AttemptAt) >= stripeCheckoutReplayWindow {
		if err := s.reconcile(ctx, b); err != nil {
			return checkoutStep{}, err
		}
		// Commit a fresh key before sending another create request.
		return reserveCheckout(b, plan), nil
	}

	id, err := s.createOrRecover(ctx, user, b)
	if errors.Is(err, ErrStripeConfiguration) {
		b.ReleaseAttempt()
		return checkoutStep{afterCommit: err}, nil
	}
	if err != nil {
		return checkoutStep{}, stacktrace.Propagatef(err, "cannot bind Stripe customer")
	}
	b.CustomerID = id
	b.AttemptAt = time.Now().UTC()
	return checkoutStep{nextAttempt: b.AttemptID}, nil
}

func (s stripeCustomers) createOrRecover(ctx context.Context, user *entities.User, b *entities.StripeBilling) (string, error) {
	params := &stripe.CustomerCreateParams{
		Email:    stripe.String(user.Email),
		Metadata: map[string]string{"user_id": user.ID.String(), "attempt_id": b.AttemptID},
	}
	params.SetIdempotencyKey("customer:" + b.AttemptID)
	customer, err := s.client.V1Customers.Create(ctx, params)
	if stripeRequestRejected(err) {
		return "", ErrStripeConfiguration
	}
	if err != nil {
		id, lookupErr := s.findByAttempt(ctx, b)
		if lookupErr != nil {
			return "", stacktrace.Propagatef(lookupErr, "cannot verify Stripe customer after failed creation")
		}
		if id == "" {
			return "", stripeFailure(err, "create Stripe customer")
		}
		return id, nil
	}
	if !s.owns(customer, user.ID) || customer.Metadata["attempt_id"] != b.AttemptID {
		return "", stacktrace.NewErrorf("could not verify Stripe customer")
	}
	return customer.ID, nil
}

func (s stripeCustomers) owns(customer *stripe.Customer, userID entities.UserID) bool {
	return customer != nil && !customer.Deleted && customer.ID != "" &&
		customer.Livemode == s.live && customer.Metadata["user_id"] == userID.String()
}

func (s stripeCustomers) verifyMigrated(ctx context.Context, b *entities.StripeBilling) error {
	customer, err := s.client.V1Customers.Retrieve(ctx, b.CustomerID, nil)
	if err != nil {
		return stripeFailure(err, "retrieve migrated Stripe customer")
	}
	// Stripe returns only the ID and deleted flag for a deleted customer.
	if customer == nil || customer.ID != b.CustomerID || (!customer.Deleted && customer.Livemode != s.live) {
		return stacktrace.NewErrorf("cannot verify migrated Stripe customer [%s]", b.CustomerID)
	}
	if owner := customer.Metadata["user_id"]; customer.Deleted || (owner != "" && owner != b.UserID.String()) {
		return stacktrace.Propagatef(errStripeCustomerTaken, "cannot use Stripe customer [%s] owned by user [%s]", b.CustomerID, owner)
	}
	return nil
}

// claim records the owner of a migrated customer in Stripe, so the account can
// still be verified and deleted after its subscription ends. Save the link
// first: only the database stops two accounts claiming the same customer.
func (s stripeCustomers) claim(ctx context.Context, b *entities.StripeBilling) error {
	if err := s.verifyMigrated(ctx, b); err != nil {
		return err
	}
	customer, err := s.client.V1Customers.Update(ctx, b.CustomerID, &stripe.CustomerUpdateParams{
		Metadata: map[string]string{"user_id": b.UserID.String(), "attempt_id": "migrated:" + b.CustomerID},
	})
	if err != nil {
		return stripeFailure(err, "claim migrated Stripe customer")
	}
	if !s.owns(customer, b.UserID) {
		return stacktrace.NewErrorf("Stripe did not confirm the owner of migrated customer [%s]", b.CustomerID)
	}
	return nil
}

// Checkout cannot start until the customer binding commits. Resolve the
// customer first, then release only the reservation, retaining the binding.
func (s stripeCustomers) reconcile(ctx context.Context, b *entities.StripeBilling) error {
	id, err := s.findByAttempt(ctx, b)
	if err != nil {
		return stacktrace.Propagatef(err, "cannot reconcile Stripe customer creation")
	}
	if id == "" && time.Since(b.AttemptAt) < stripeCheckoutReplayWindow {
		return ErrStripePending
	}
	b.CustomerID = id
	b.ReleaseAttempt()
	return nil
}

func (s stripeCustomers) findByAttempt(ctx context.Context, b *entities.StripeBilling) (string, error) {
	if b.AttemptID == "" || b.AttemptAt.IsZero() {
		return "", ErrStripePending
	}
	// List rather than Search: Stripe's search index can lag behind writes.
	// A customer's email can change, so only metadata establishes ownership.
	params := &stripe.CustomerListParams{
		CreatedRange: &stripe.RangeQueryParams{
			GreaterThanOrEqual: b.AttemptAt.Add(-time.Minute).Unix(),
			LesserThanOrEqual:  b.AttemptAt.Add(stripeCheckoutReplayWindow + time.Minute).Unix(),
		},
	}
	params.Limit = stripe.Int64(100)
	var match string
	for customer, err := range s.client.V1Customers.List(ctx, params).All(ctx) {
		if err != nil {
			return "", stripeFailure(err, "list Stripe customers")
		}
		match, err = s.matchAttempt(customer, b, match)
		if err != nil {
			return "", err
		}
	}
	return match, nil
}

func (s stripeCustomers) matchAttempt(customer *stripe.Customer, b *entities.StripeBilling, previous string) (string, error) {
	if customer == nil || customer.ID == "" || customer.Livemode != s.live {
		return "", stacktrace.NewErrorf("cannot verify Stripe customer list")
	}
	attempt := customer.Metadata["attempt_id"]
	if attempt == "" && customer.Metadata["user_id"] == b.UserID.String() {
		return "", stacktrace.NewErrorf("Stripe customer predates attempt metadata; manual reconciliation required")
	}
	if attempt != b.AttemptID {
		return previous, nil
	}
	if previous != "" || !s.owns(customer, b.UserID) {
		return "", stacktrace.NewErrorf("cannot uniquely identify Stripe customer attempt")
	}
	return customer.ID, nil
}

func (s stripeCustomers) forDeletion(ctx context.Context, b *entities.StripeBilling) (*stripe.Customer, error) {
	if unboundStripeAttempt(b) {
		if err := s.reconcile(ctx, b); err != nil || b.CustomerID == "" {
			return nil, err
		}
	}
	customer, err := s.client.V1Customers.Retrieve(ctx, b.CustomerID, nil)
	if err != nil {
		return nil, stripeFailure(err, "retrieve Stripe customer before deletion")
	}
	if customer == nil || customer.ID != b.CustomerID {
		return nil, stacktrace.NewErrorf("unexpected Stripe customer before deletion")
	}
	// Stripe returns only the ID and deleted flag if a previous attempt succeeded.
	if !customer.Deleted && !s.owns(customer, b.UserID) {
		return nil, stacktrace.NewErrorf("cannot verify Stripe customer ownership before deletion")
	}
	return customer, nil
}

// Lemon customers can pay for several httpSMS accounts, and deleting a Stripe
// customer cancels all of its subscriptions.
func (s stripeCustomers) checkOtherSubscriptions(ctx context.Context, b *entities.StripeBilling) error {
	params := &stripe.SubscriptionListParams{Customer: stripe.String(b.CustomerID)}
	for sub, err := range s.client.V1Subscriptions.List(ctx, params).All(ctx) {
		if err != nil {
			return stripeFailure(err, "list Stripe customer subscriptions")
		}
		if sub.ID != b.SubscriptionID && !stripeTerminated(sub) {
			return stacktrace.NewErrorf("Stripe customer [%s] of user [%s] has another subscription [%s]", b.CustomerID, b.UserID, sub.ID)
		}
	}
	return nil
}

func (s stripeCustomers) delete(ctx context.Context, customerID string) error {
	customer, err := s.client.V1Customers.Delete(ctx, customerID, nil)
	if err != nil {
		return stripeFailure(err, "delete Stripe customer")
	}
	if customer == nil || customer.ID != customerID || !customer.Deleted {
		return stacktrace.NewErrorf("Stripe did not confirm customer deletion")
	}
	return nil
}
