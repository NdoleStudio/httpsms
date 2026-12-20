# Test Stripe Managed Payments locally

Use the **claimed Lemon Squeezy migration sandbox**, not live mode, a different sandbox or imported Payment Links. Start with a working local httpSMS installation, an isolated database and disposable signed-in users. Existing Lemon Squeezy subscriptions and lifetime plans stay with their current provider. This exercise does not migrate customers.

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
STRIPE_SANDBOX=true
STRIPE_SECRET_KEY=sk_test_<migration-sandbox-secret>
STRIPE_WEBHOOK_SECRET=whsec_<active-forwarder-secret>
STRIPE_WEB_URL=http://localhost:3000
STRIPE_PRICE_IDS='{"5k-monthly":"price_<5k-month>","5k-yearly":"price_<5k-year>","10k-monthly":"price_<10k-month>","10k-yearly":"price_<10k-year>","20k-monthly":"price_<20k-month>","20k-yearly":"price_<20k-year>","50k-monthly":"price_<50k-month>","100k-monthly":"price_<100k-month>","200k-monthly":"price_<200k-month>"}'
```

Set `API_BASE_URL=http://localhost:8000` in `web\.env`. Run `go run .` from `api` and `pnpm dev` from `web` in separate terminals. Restart the API after configuration or signing-secret changes. `STRIPE_WEB_URL` is a loopback **origin**, not a path. No client-side Stripe flag is needed.

Open `http://localhost:3000/billing` as a fresh free user. The authenticated `GET /stripe/status` should return `data` with `enabled: true`, `checkout: true`, `portal: false`, `pending: false`. Portal and checkout eligibility are independent: a former subscriber can download invoices and buy another plan after settlement, while an unpaid subscriber can access the portal but cannot start a second subscription. If the picker is absent, check the sandbox, server configuration and account eligibility before proceeding. Do not follow a legacy checkout link.

## Exercise the real sandbox

Use only [Stripe test payment methods](https://docs.stripe.com/testing), a future expiry and a test CVC. For each run, compare the Dashboard customer, subscription, invoices and event deliveries with the refreshed billing page and authenticated `/v1/users/me`. Note usage and its window **before** each change.

1. **Selection and abandonment.** Expect 5,000 monthly by default. Switch from yearly to 50,000, 100,000 or 200,000: Yearly disables, **Monthly only** appears and only the monthly price is shown. Both **Upgrade Plan** and **Continue to Stripe** submit just the selected plan ID to `POST /stripe/checkout`. Cancel hosted Checkout: `/billing?stripe=cancel` leaves the plan unchanged. Retry the same plan in two tabs: expect one customer and one open session. Changing plans expires the previous open session.
2. **Purchase.** Exercise each table entry with a fresh free account. Verify hosted Checkout uses Managed Payments, the mapped price, quantity one and the correct account. Check tax, currency and promotion code entry; test a discount only with a configured sandbox code. Pay with `4242 4242 4242 4242`. Confirm a paid invoice, successful signed delivery and exactly one subscription. `/billing?stripe=success` only requests a refresh. Verify the correct plan, dates and quota after confirmation, e.g. 120 already used becomes **120 of 5,000**, not zero.
3. **Failure and delay.** Decline a first payment with `4000 0000 0000 0002`: no paid access. Retry with a success card. Separately use a supported delayed payment method's test success and failure cases where available. To isolate delayed delivery, pause CLI forwarding before completing Checkout, then resume and resend the missing events below. After bounded polling, unresolved settlement must show pending, block another checkout and prevent account deletion. Use **Check status** after delivery. A failed first payment stays free. A delayed webhook is not proof of asynchronous settlement.
4. **Portal and changes.** **Manage billing** must open only the owner's Stripe portal via `POST /stripe/portal`. Verify invoices and payment details, not Lemon Squeezy forms. Switch up and down, including a billing interval change. Return to `/billing?stripe=portal` and verify the page refreshes while waiting for delayed webhooks. Verify immediate prorated invoices and no usage reset. Repeat an upgrade with the failing method below; the higher allowance must wait for payment. Check an unrelated user is unchanged. Confirm existing Lemon Squeezy and lifetime users do not see Stripe actions.
5. **Renewal and recovery.** Use [Run simulation](https://docs.stripe.com/billing/testing) on the linked sandbox subscription if available; otherwise wait for the actual renewal. Verify a paid renewal advances dates once. Separately use the attachable failure test card `4000 0000 0000 0341` as the default for the next invoice. During `past_due` retries retain the last paid allowance and portal access. Correct the failing payment method and pay the invoice; verify recovery. In a separate run exhaust retries and confirm cancellation and free access. `unpaid` also means free, with recovery available while linked.
6. **Refund, cancellation and deletion.** Refund a test charge without canceling: access stays. Schedule cancellation: retain access to period end. Undo and check the renewal date, then cancel again and verify free access at the effective end. Test deletion only with disposable accounts: billable, recoverable, processing or uncertain payments must block it, even after cancellation. An abandoned open session must expire first. Once canceled and settlement is confirmed, normal deletion rules apply.

## Replay and troubleshoot

Use real event IDs from the same sandbox exercise, not unrelated `stripe trigger` fixtures. With the listener running, [resend](https://docs.stripe.com/cli/events/resend) from another terminal targeting the same sandbox:

```powershell
stripe events resend "evt_<event-id>"
```

For the registered ngrok destination instead, use Workbench **Resend** or `stripe events resend "evt_<event-id>" --webhook-endpoint="we_<destination-id>"`. Expect HTTP 204. Repeat an `invoice.paid` event, then resend an older paid event after cancellation or replacement. Verify no duplicate allowance, date changes, usage reset or revival of an old plan.

For HTTP 400 check the signing secret, body, version and sandbox mode. For a processing failure, check price mapping, customer association and Stripe availability, fix the cause and resend. Never grant access from a redirect or edit entitlements to unblock a test. If a Checkout creation response was lost, retry the same choice; after 24 hours an unresolved attempt requires manual reconciliation against sandbox sessions and subscriptions before proceeding.

Record passed, failed and unavailable cases separately. Mock tests are not proof of a real payment. Finish outstanding payments and cancellations, remove any temporary destination and tunnel, stop the listener, then unset `STRIPE_SANDBOX` and the Stripe settings and restart the API. Checkout is off by default.

If you disable the sandbox with an outstanding Stripe reservation, that account cannot start a Lemon Squeezy checkout. Re-enable the same sandbox, reconcile any missing events and check billing status to confirm expiration or settlement. Account deletion returns HTTP 409 while billing is pending; retry after settlement and cancellation.

Open and draft invoices still block deletion and another checkout after cancellation, even with automatic collection off. Resolve outstanding sandbox invoices in Stripe, then check billing status again. A paid, void or uncollectible invoice no longer blocks release.

If a previously opened Lemon Squeezy checkout completes during a Stripe reservation, the local webhook returns an error for retry instead of acknowledging an unapplied purchase. Check both providers for payment before resolving the reservation. If automatic retries have ended, resend the Lemon Squeezy creation webhook after resolution.
