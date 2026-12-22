package services

import (
	"encoding/json/v2"
	"net/url"
	"strings"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/NdoleStudio/stacktrace"
	"github.com/stripe/stripe-go/v87"
)

type stripeCatalog map[entities.SubscriptionName]string

func (catalog stripeCatalog) price(plan entities.SubscriptionName) string {
	return catalog[stripePlanID(plan)]
}

func stripePrefixed(value, prefix string) bool {
	return strings.HasPrefix(value, prefix) && len(value) > len(prefix)
}

func stripeBillingURL(raw string, live bool) (string, error) {
	origin, err := url.Parse(raw)
	if err != nil || !stripeWebOrigin(origin) {
		return "", stacktrace.NewErrorf("STRIPE_WEB_URL must be a web origin without a path")
	}
	if live {
		if origin.Scheme != "https" || origin.Host != "httpsms.com" {
			return "", stacktrace.NewErrorf("live STRIPE_WEB_URL must be https://httpsms.com")
		}
		return "https://httpsms.com/billing", nil
	}
	switch origin.Hostname() {
	case "localhost", "127.0.0.1", "::1":
		return origin.Scheme + "://" + origin.Host + "/billing", nil
	default:
		return "", stacktrace.NewErrorf("STRIPE_WEB_URL must use a loopback host")
	}
}

func stripeWebOrigin(origin *url.URL) bool {
	return (origin.Scheme == "http" || origin.Scheme == "https") &&
		origin.User == nil && origin.RawQuery == "" && !origin.ForceQuery &&
		origin.Fragment == "" && (origin.Path == "" || origin.Path == "/")
}

func stripePricesByPlan(raw string) (stripeCatalog, error) {
	plans := []entities.SubscriptionName{
		entities.SubscriptionName5KMonthly, entities.SubscriptionName5KYearly, entities.SubscriptionName10KMonthly,
		entities.SubscriptionName10KYearly, entities.SubscriptionName20KMonthly, entities.SubscriptionName20KYearly,
		entities.SubscriptionName50KMonthly, entities.SubscriptionName100KMonthly, entities.SubscriptionName200KMonthly,
	}
	var prices stripeCatalog
	if err := json.Unmarshal([]byte(raw), &prices); err != nil || len(prices) != len(plans) {
		return nil, stacktrace.NewErrorf("STRIPE_PRICE_IDS must map the nine recurring plans")
	}
	for legacy, plan := range stripePlanAliases {
		if price, ok := prices[legacy]; ok {
			prices[plan] = price
			delete(prices, legacy)
		}
	}
	seen := make(map[string]bool)
	for _, plan := range plans {
		price := prices[plan]
		if !stripePrefixed(price, "price_") || seen[price] {
			return nil, stacktrace.NewErrorf("missing or duplicate Stripe price for %s", plan)
		}
		seen[price] = true
	}
	return prices, nil
}

// Accept original price-map keys and in-flight checkouts without creating
// duplicate catalog entries or renaming previously granted subscriptions.
var stripePlanAliases = map[entities.SubscriptionName]entities.SubscriptionName{
	entities.SubscriptionNameProMonthly:   entities.SubscriptionName5KMonthly,
	entities.SubscriptionNameProYearly:    entities.SubscriptionName5KYearly,
	entities.SubscriptionNameUltraMonthly: entities.SubscriptionName10KMonthly,
	entities.SubscriptionNameUltraYearly:  entities.SubscriptionName10KYearly,
}

func stripePlanID(plan entities.SubscriptionName) entities.SubscriptionName {
	if id, ok := stripePlanAliases[plan]; ok {
		return id
	}
	return plan
}

func stripePriceMatchesMode(price *stripe.Price, live bool) bool {
	return price != nil && price.ID != "" && price.Livemode == live
}

func (catalog stripeCatalog) plan(price string) entities.SubscriptionName {
	for name, id := range catalog {
		if id == price {
			return name
		}
	}
	return ""
}

func (catalog stripeCatalog) planForSubscription(price string, original entities.SubscriptionName) entities.SubscriptionName {
	plan := catalog.plan(price)
	// The checkout plan survives payment failures, unlike the user's current allowance.
	if _, legacy := stripePlanAliases[original]; legacy {
		for name, id := range stripePlanAliases {
			if id == plan {
				return name
			}
		}
	}
	return plan
}
