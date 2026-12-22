# Test Stripe Managed Payments locally

Use the **claimed Lemon Squeezy migration sandbox**, not live mode, a different sandbox or imported Payment Links. Start with a working local httpSMS installation, an isolated database and disposable signed-in users. Existing Lemon Squeezy subscriptions and lifetime plans stay with their current provider. This exercise does not migrate customers. See [Migrate existing subscriptions](#migrate-existing-subscriptions) for that step.

New Stripe checkouts use quota names such as `5k-monthly` and `10k-yearly`. Existing Pro and Ultra subscriptions keep their original names. Use the mapped prices below, not the older $6/month or $60/year Pro prices. No duplicate products are required.

## Check the sandbox first

1. In the Stripe Dashboard account picker, select the migration sandbox. Record its sandbox account ID for the CLI. Confirm [Managed Payments](https://docs.stripe.com/payments/managed-payments/set-up) is available and enabled there. Verify the business, buyer location and each copied product's actual tax code meet [eligibility requirements](https://docs.stripe.com/payments/managed-payments/eligibility). Stop if any are ineligible.
2. Under **Product catalog**, match each active recurring Price to the table. Disable **Checkout upsells** on all nine sandbox prices. Checkout must complete with exactly one unit of the selected price; a different price or quantity will not grant access. Use the portal for later plan changes. Check currency, amount, interval and tax behavior. Copy nine distinct sandbox `price_…` IDs, not product IDs or links. Prices below are USD base amounts; Stripe shows final tax, discounts and currency. **Yearly billing still gives a monthly message allowance.**

   | Messages/month | Monthly plan and price | Yearly plan and price |
   | -------------: | ---------------------- | --------------------- |
   |          5,000 | `5k-monthly` $10       | `5k-yearly` $100      |
   |         10,000 | `10k-monthly` $20      | `10k-yearly` $200     |
   |         20,000 | `20k-monthly` $35      | `20k-yearly` $350     |
   |         50,000 | `50k-monthly` $89      | —                     |
   |        100,000 | `100k-monthly` $175    | —                     |
   |        200,000 | `200k-monthly` $350    | —                     |

3. Save the sandbox's **default** [Customer Portal configuration](https://docs.stripe.com/customer-management/configure-portal). Enable payment method updates, invoice history and switching among exactly these nine prices. Apply changes immediately and invoice prorations immediately. Allow cancellation at period end, not immediately. Keep quantity fixed at one; no trials, pauses or lifetime sales.
4. Under **Billing → Revenue recovery → [Retries](https://docs.stripe.com/billing/revenue-recovery/smart-retries)**, verify the subscription retry schedule and set the final action to **cancel the subscription**. Do not leave it indefinitely `past_due`. Check for overriding automations before renewal tests.

## Forward signed events

Use **one** forwarding method at a time. The API expects account **snapshot** events, the original body and `Stripe-Signature` on `POST /stripe/event` (no `/v1` prefix). Match the webhook API version to stripe-go v87.3.0 (`2026-12-16.endive`).

With a [current Stripe CLI](https://docs.stripe.com/cli), authorize only the migration sandbox. Replace the example `acct_…` with its full ID and verify the active sandbox against the Dashboard before listening. Never pass `--live`.

```powershell
stripe login
stripe login list
stripe switch "acct_<migration-sandbox-id>"
stripe login list
```

In that terminal, start the [listener](https://docs.stripe.com/cli/listen) and keep it running:

```powershell
$events = 'checkout.session.completed,checkout.session.async_payment_succeeded,checkout.session.async_payment_failed,checkout.session.expired,invoice.paid,invoice.payment_failed,invoice.updated,invoice.voided,invoice.marked_uncollectible,customer.subscription.created,customer.subscription.updated,customer.subscription.deleted'
stripe listen --events-from all --events $events --forward-to http://localhost:8000/stripe/event
```

Use the `whsec_…` printed by **this listener**, not a Dashboard secret. `--events-from all` includes CLI replays delivered through the local Connect endpoint. The CLI uses the account's default API version; if incompatible, use `--latest` only if it matches the SDK, or use a versioned destination below.

**ngrok alternative:** If explicitly authorized, use `ngrok http <proxy-port>` against a local proxy that forwards **only** `POST /stripe/event` unchanged to the API. Do not expose the whole app or log request bodies. In the same sandbox's **Workbench → Webhooks**, create a temporary **Your account → Snapshot** destination at `https://<ngrok-host>/stripe/event` with the version and all 12 events above. Use **that destination's** signing secret instead. Keep the browser return origin local.

## Configure and launch

In the existing ignored `api\.env`, replace each placeholder value with its complete sandbox key, signing secret or Price ID, including the prefix exactly once. Keep `STRIPE_PRICE_IDS` as one JSON line. Never put credentials or session URLs in the web app, logs, screenshots or git.

```dotenv
ENV=local
APP_PORT=8000
STRIPE_MODE=sandbox
STRIPE_SECRET_KEY=rk_test_<migration-sandbox-secret>
STRIPE_WEBHOOK_SECRET=whsec_<active-forwarder-secret>
STRIPE_WEB_URL=http://localhost:3000
STRIPE_PRICE_IDS='{"5k-monthly":"price_<5k-month>","5k-yearly":"price_<5k-year>","10k-monthly":"price_<10k-month>","10k-yearly":"price_<10k-year>","20k-monthly":"price_<20k-month>","20k-yearly":"price_<20k-year>","50k-monthly":"price_<50k-month>","100k-monthly":"price_<100k-month>","200k-monthly":"price_<200k-month>"}'
```

Use a sandbox restricted (`rk_test_...`) or standard secret (`sk_test_...`) key. Set `API_BASE_URL=http://localhost:8000` in `web\.env`. Run `go run .` from `api` and `pnpm dev` from `web` in separate terminals. Restart the API after configuration or signing-secret changes. `STRIPE_WEB_URL` is a loopback **origin**, not a path. No client-side Stripe flag is needed.

Open `http://localhost:3000/billing` as a fresh free user. The authenticated `GET /stripe/status` should return `data` with `enabled: true`, `checkout: true`, `portal: false`, `pending: false`. Portal and checkout eligibility are independent: a former subscriber can download invoices and buy another plan after settlement, while an unpaid subscriber can access the portal but cannot start a second subscription. If the picker is absent, check the sandbox, server configuration and account eligibility before proceeding. Do not follow a legacy checkout link.

## Exercise the real sandbox

Use only [Stripe test payment methods](https://docs.stripe.com/testing), a future expiry and a test CVC. For each run, compare the Dashboard customer, subscription, invoices and event deliveries with the refreshed billing page and authenticated `/v1/users/me`. Note usage and its window **before** each change.

After a payment, open **Subscription Payments** on `/billing` and select **Download Invoice**. Verify the PDF matches the Stripe invoice, including currency and tax, without a Lemon Squeezy form. Repeat after cancellation takes effect. The authenticated `GET /stripe/invoices` requires invoice read access and returns recent paid subscription invoices for the linked customer. When `GET /stripe/status` reports `invoices: true`, these downloads remain available even if Lemon Squeezy now manages the subscription. Do not log or share the signed PDF links.

1. **Selection and abandonment.** Expect 5,000 monthly by default. Switch from yearly to 50,000, 100,000 or 200,000: Yearly disables, **Monthly only** appears and only the monthly price is shown. Both **Upgrade Plan** and **Continue to Stripe** submit just the selected plan ID to `POST /stripe/checkout`. Cancel hosted Checkout: `/billing?stripe=cancel` leaves the plan unchanged. Retry the same plan in two tabs: expect one customer and one open session. Changing plans expires the previous open session.
2. **Purchase.** Exercise each table entry with a fresh free account. Verify hosted Checkout uses Managed Payments, the mapped price, quantity one and the correct account. Check tax, currency and promotion code entry; test a discount only with a configured sandbox code. Pay with `4242 4242 4242 4242`. Confirm a paid invoice, successful signed delivery and exactly one subscription. `/billing?stripe=success` only requests a refresh. Verify the correct plan, dates and quota after confirmation, e.g. 120 already used becomes **120 of 5,000**, not zero.
3. **Failure and delay.** Decline a first payment with `4000 0000 0000 0002`: no paid access. Retry with a success card. Separately use a supported delayed payment method's test success and failure cases where available. To isolate delayed delivery, pause CLI forwarding before completing Checkout, then resume and resend the missing events below. After bounded polling, unresolved settlement must show pending, block another checkout and prevent account deletion. Use **Check status** after delivery. A failed first payment stays free. A delayed webhook is not proof of asynchronous settlement.
4. **Portal and changes.** **Manage billing** must open only the owner's Stripe portal via `POST /stripe/portal`. Verify invoices and payment details, not Lemon Squeezy forms. Switch up and down, including a billing interval change. Return to `/billing?stripe=portal` and verify the page refreshes while waiting for delayed webhooks. Verify immediate prorated invoices and no usage reset. Repeat an upgrade with the failing method below; the higher allowance must wait for payment. Check an unrelated user is unchanged. Confirm existing Lemon Squeezy and lifetime users do not see Stripe checkout or portal actions.
5. **Renewal and recovery.** Use [Run simulation](https://docs.stripe.com/billing/testing) on the linked sandbox subscription if available; otherwise wait for the actual renewal. Verify a paid renewal advances dates once. Separately use the attachable failure test card `4000 0000 0000 0341` as the default for the next invoice. During `past_due` retries retain the last paid allowance and portal access. Correct the failing payment method and pay the invoice; verify recovery. In a separate run exhaust retries and confirm cancellation and free access. `unpaid` also means free, with recovery available while linked.
6. **Refund, cancellation and deletion.** Refund a test charge without canceling: access stays. Schedule cancellation: retain access to period end. Undo and check the renewal date, then cancel again and verify free access at the effective end. On a separate disposable account, stop renewal, leave the portal open and delete the account before the paid period ends. Verify Stripe reports the linked customer as deleted and the old portal cannot resume billing. Resumed subscriptions, open or draft invoices, processing payments and uncertain states still block deletion. An abandoned open session must expire first.

## Replay and troubleshoot

Use real event IDs from the same sandbox exercise, not unrelated `stripe trigger` fixtures. With the listener running, [resend](https://docs.stripe.com/cli/events/resend) from another terminal targeting the same sandbox:

```powershell
stripe events resend "evt_<event-id>"
```

For the registered ngrok destination instead, use Workbench **Resend** or `stripe events resend "evt_<event-id>" --webhook-endpoint="we_<destination-id>"`. Expect HTTP 204. Repeat an `invoice.paid` event, then resend an older paid event after cancellation or replacement. Verify no duplicate allowance, date changes, usage reset or revival of an old plan.

For HTTP 400 check the signing secret, body, version and sandbox mode. For a processing failure, check price mapping, customer association and Stripe availability, fix the cause and resend. Never grant access from a redirect or edit entitlements to unblock a test.

If Stripe customer creation times out, retry checkout. The API preserves the attempt ID across status checks and reuses the original customer creation key for up to 24 hours. After an uncertain response, before retrying an older attempt, or before deleting an account with an unresolved customer, it checks Stripe customer metadata for the matching `user_id` and `attempt_id`. Failed or ambiguous lookups keep the reservation. Never link a customer by email alone.

If a Checkout Session response was lost, retry the same choice. The API uses the original idempotency key for up to 24 hours. On an ambiguous error or after that window, it looks up the customer's sessions by `client_reference_id`. An open session can be resumed; completed sessions still require a signed webhook. An expired session, or a successful lookup confirming no session after 24 hours, allows a fresh attempt. Failed or ambiguous lookups keep the reservation. Check Stripe before manually resolving conflicting or untagged legacy sessions.

Record passed, failed and unavailable cases separately. Mock tests are not proof of a real payment. Finish outstanding payments and cancellations, remove any temporary destination and tunnel, stop the listener, then set `STRIPE_MODE=disabled` and restart the API. Stripe is off by default. For compatibility, `STRIPE_SANDBOX=true` selects sandbox only when `STRIPE_MODE` is absent.

If you disable the sandbox with an outstanding Stripe reservation, that account cannot start a Lemon Squeezy checkout. Re-enable the same sandbox, reconcile any missing events and check billing status to confirm expiration or settlement. Account deletion requires the matching Stripe mode even for former customers. It [deletes the linked Stripe customer](https://docs.stripe.com/api/customers/delete) and ends any remaining subscription immediately. If Stripe cannot confirm deletion, the local account and mapping remain available for retry.

Open and draft invoices still block deletion and another checkout after cancellation, even with automatic collection off. Resolve outstanding sandbox invoices in Stripe, then check billing status again. A paid, void or uncollectible invoice no longer blocks release.

If a previously opened Lemon Squeezy checkout completes during a Stripe reservation, the local webhook returns an error for retry instead of acknowledging an unapplied purchase. Check both providers for payment before resolving the reservation. If automatic retries have ended, resend the Lemon Squeezy creation webhook after resolution.

## Production: new subscriptions only

Deploy the API and web app with Stripe disabled before enabling live purchases. Use separate databases for local testing and production. Do not import sandbox billing rows into production.

1. Follow the [Lemon Squeezy go-live guide](https://docs.lemonsqueezy.com/migration/guide/go-live). Activate Managed Payments, copy the nine prices to live mode, verify tax codes, discounts and currencies, and configure the live portal and retries as above. Do not create 100% off coupons: a plan is only granted for an invoice line with a positive amount. Keep the customer mapping report. This integration creates Checkout Sessions, not Payment Links, and does not link imported customers by email. An imported customer is linked only when Lemon Squeezy migrates their subscription.
2. Register a **live** account snapshot destination at `https://api.httpsms.com/stripe/event` with the API version and 12 events listed above. Use its signing secret, not the local CLI secret.
3. Set these **API runtime** values together on the `http-sms-api` Cloud Run service, using Secret Manager for credentials. Do not edit the web build or commit secrets. If `DATABASE_MIGRATION_SKIP` is set, apply the API migrations to `stripe_billings` (including `billing_anchor_invoice_id`, `lemon_subscription_id`, `migrated_price_id` and `migrated_period_end`) and `stripe_events` before directing traffic to the live revision.

   | Variable | Production value |
   | --- | --- |
   | `ENV` | `production` |
   | `STRIPE_MODE` | `live` |
   | `STRIPE_SECRET_KEY` | Live restricted (`rk_live_...`) or standard secret (`sk_live_...`) key |
   | `STRIPE_WEBHOOK_SECRET` | Live destination signing secret (`whsec_...`) |
   | `STRIPE_WEB_URL` | `https://httpsms.com` |
   | `STRIPE_PRICE_IDS` | Same one-line JSON map as above, replacing every value with a **live** price ID. In Cloud Run, omit the surrounding shell quotes. |

4. For a [restricted key](https://docs.stripe.com/keys), grant customer, Checkout Session and billing portal session writes, and subscription and invoice reads (including invoice lines). Startup checks key type and mode, not Stripe permissions. Verify `/stripe/status` for an eligible free account, then monitor the first real purchase, signed webhook delivery, paid allowance and portal access. Keep existing Lemon Squeezy credentials, webhooks and subscriptions active. Retire old links for **new** purchases only. Migrate existing subscriptions separately, as described below.

## Migrate existing subscriptions

Copying customers to Stripe changes nothing in httpSMS. Moving their subscriptions does: Lemon Squeezy sends one `subscription_migrated` event for each, marks its own copy as expired and stops sending updates. That event holds the only link between the two subscriptions. The API uses it to replace the Lemon subscription ID with the Stripe one, keeping the current plan and dates. Complete these steps **before** scheduling the first batch in the [migration guide](https://docs.lemonsqueezy.com/migration/guide):

1. Deploy this version of the API with `STRIPE_MODE=live` and confirm the `stripe_billings` columns listed above exist. The restricted key needs customer reads and writes, because linking records the httpSMS `user_id` on the Stripe customer.
2. In Lemon Squeezy, add `subscription_migrated` to the events of the existing `https://api.httpsms.com/lemonsqueezy/event` webhook. Keep the other events. Subscriptions that have not moved still need them.
3. Optionally, simulate `subscription_migrated` from a test mode subscription and expect HTTP 204. Simulated events have no Stripe IDs, so nothing is linked, and test mode webhooks are separate, so this does not check the live webhook. Lemon Squeezy cannot migrate test mode subscriptions, so the first real batch is the first full test. Keep it small.
4. After each batch, compare the subscription mapping report with `stripe_billings`: each `ls_subscription_id` should appear as `lemon_subscription_id` with the matching Stripe customer and subscription. The row clears its subscription fields once the subscription ends.

A failed link returns HTTP 500 and leaves the user on their current plan. Lemon Squeezy retries only briefly, so fix the cause and resend the event from its webhook log. Linking reads the current Stripe state, so resending late is safe, but until it succeeds Stripe renewals and cancellations do not reach that user.

These cases need manual work:

- **Two httpSMS accounts under one Lemon Squeezy customer.** Both subscriptions move to one Stripe customer, which can belong to only one httpSMS account. The second link fails and that account keeps its old plan. Cancel its subscription in Stripe. Once it has ended, resend the `subscription_migrated` event. The account then moves to the free plan and can subscribe again. Until then, the first account cannot be deleted, because deleting a Stripe customer cancels all of its subscriptions. If the first account was deleted before the second subscription moved, resolve the second account the same way.
- **Users who already had a Stripe customer.** The migrated customer replaces it. The API logs both IDs. Earlier Stripe invoices no longer appear on the billing page, and deleting the account does not delete the earlier customer.
- **A plan you changed in Stripe before the link succeeded.** The link fails because the plans no longer match. Change it back in Stripe, resend the `subscription_migrated` event, then make the change again. Users cannot cause this, because they only get the Stripe portal once linked.
- **PayPal and usage-based subscriptions.** Lemon Squeezy cannot migrate them. Those users must subscribe again after their Lemon Squeezy subscription ends.

Past Lemon Squeezy invoices are not shown on the billing page after a subscription moves.

## Turning Stripe off

`STRIPE_MODE=disabled` also disables the Stripe webhook and portal. Do not use it as a checkout-only pause for existing Stripe customers. If rollback is necessary, reconcile in-flight purchases and replay missed events after restoring the same live configuration.
