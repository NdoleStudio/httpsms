import assert from 'node:assert/strict'
import { mock, test } from 'node:test'
import { createPinia, setActivePinia } from 'pinia'
import { ref } from 'vue'
import { useBillingStore } from './billing'

function setupStore(...responses: unknown[]) {
  const calls: { path: string; method: string; body?: unknown }[] = []
  function apiFetch(
    path: string,
    options?: { method?: string; body?: unknown },
  ) {
    calls.push({ path, method: options?.method ?? 'GET', body: options?.body })
    assert.ok(responses.length, `Unexpected request to ${path}`)
    const response = responses.shift()
    return response instanceof Error
      ? Promise.reject(response)
      : Promise.resolve(response)
  }
  Object.assign(globalThis, {
    ref,
    useApi: () => ({ apiFetch }),
    useNotificationsStore: () => ({ addNotification: mock.fn() }),
  })
  setActivePinia(createPinia())
  return { store: useBillingStore(), calls }
}

void test('Stripe billing uses the authenticated API with just the selected plan', async () => {
  const status = { enabled: true, portal: true, pending: false, checkout: true }
  const checkout = 'https://checkout.stripe.com/c/pay/cs_test_123#abc'
  const portal = 'https://billing.stripe.com/p/session/test_123'
  const { store, calls } = setupStore(
    { data: status },
    { data: checkout },
    { data: portal },
  )
  assert.deepEqual(await store.getStripeBilling(), status)
  assert.equal(await store.startStripeCheckout('50k-monthly'), checkout)
  assert.equal(await store.openStripePortal(), portal)
  assert.deepEqual(calls, [
    { path: '/stripe/status', method: 'GET', body: undefined },
    {
      path: '/stripe/checkout',
      method: 'POST',
      body: { plan: '50k-monthly' },
    },
    { path: '/stripe/portal', method: 'POST', body: undefined },
  ])
})

void test('Stripe invoice downloads use the signed URL and the payment currency', async () => {
  const invoice = {
    id: 'in_paid',
    created_at: '2026-12-01T00:00:00Z',
    currency: 'usd',
    amount_paid: 1100,
    tax: 100,
    pdf: 'https://invoice.stripe.com/i/acct_test/in_paid/pdf?s=test',
  }
  const { store, calls } = setupStore({
    data: [invoice, { ...invoice, id: 'in_yen', currency: 'jpy', pdf: '' }],
  })
  const [paid, yen] = await store.getStripeInvoices()
  assert.equal(calls[0]?.path, '/stripe/invoices')
  assert.equal(paid?.pdf, invoice.pdf)
  assert.equal(paid?.attributes.tax_formatted, '$1.00')
  assert.equal(paid?.attributes.total_formatted, '$11.00')
  assert.match(yen?.attributes.total_formatted ?? '', /1,100$/)
  assert.ok(!yen?.pdf)
  for (const pdf of [
    'http://invoice.stripe.com/invoice',
    'https://invoice.stripe.com.example.org/invoice',
  ]) {
    const { store: invalid } = setupStore({ data: [{ ...invoice, pdf }] })
    await assert.rejects(() => invalid.getStripeInvoices())
  }
})

void test('Stripe invoice amounts use charge units rather than browser display digits', async () => {
  for (const [currency, amount, tax, totalText, taxText] of [
    ['afn', 1234, 123, '12.34', '1.23'],
    ['isk', 1200, 100, '12', '1'],
    ['ugx', 1200, 100, '12', '1'],
    ['bhd', 12340, 1230, '12.340', '1.230'],
  ] as const) {
    const { store } = setupStore({
      data: [
        {
          id: 'in_paid',
          created_at: '2026-12-01T00:00:00Z',
          currency,
          amount_paid: amount,
          tax,
          pdf: '',
        },
      ],
    })
    const [payment] = await store.getStripeInvoices()
    assert.ok(payment)
    assert.equal(
      payment.attributes.total_formatted.replace(/^\D+/, ''),
      totalText,
    )
    assert.equal(payment.attributes.tax_formatted.replace(/^\D+/, ''), taxText)
  }
})

void test('disabled Stripe can still report a reserved account', async () => {
  const data = { enabled: false, portal: false, pending: true, checkout: false }
  const { store } = setupStore({ data })
  assert.deepEqual(await store.getStripeBilling(), data)
})

void test('a failed Stripe status request never enables a second provider', async () => {
  const missing = (origin: string, status: number) =>
    Object.assign(new Error('status unavailable'), {
      response: { status, url: `${origin}/stripe/status` },
    })
  const { store } = setupStore(
    missing('https://api.httpsms.com', 404),
    missing('http://localhost:8000', 404),
    missing('https://api.httpsms.com', 500),
  )
  await assert.rejects(() => store.getStripeBilling())
  await assert.rejects(() => store.getStripeBilling())
  await assert.rejects(() => store.getStripeBilling())
})

void test('Lemon portal redirects must use a trusted HTTPS destination', async () => {
  const portal = 'https://httpsms.lemonsqueezy.com/billing?signature=test'
  const { store } = setupStore({ data: portal })
  assert.equal(await store.getSubscriptionUpdateLink(), portal)
  for (const data of [
    'http://httpsms.lemonsqueezy.com/',
    'https://notlemonsqueezy.com/',
  ]) {
    const { store: invalid } = setupStore({ data })
    await assert.rejects(() => invalid.getSubscriptionUpdateLink())
  }
})

void test('aborted usage requests stop quietly while active failures propagate', async () => {
  const failure = new Error('offline')
  const { store } = setupStore(failure, failure, failure, failure)
  const signal = AbortSignal.abort()
  for (const load of [store.loadBillingUsage, store.loadBillingUsageHistory]) {
    await assert.doesNotReject(() => load(signal))
    await assert.rejects(() => load(), failure)
  }
})

void test('invalid billing responses never enable legacy checkout or redirect', async () => {
  for (const data of [
    null,
    undefined,
    {},
    { enabled: 'false', portal: false, pending: false, checkout: false },
    { enabled: false, portal: true, pending: false, checkout: false },
    { enabled: true, portal: false, checkout: false },
    { enabled: true, portal: true, pending: false },
    { enabled: false, portal: false, pending: false, checkout: true },
    { enabled: true, portal: false, pending: true, checkout: true },
  ]) {
    const { store } = setupStore({ data })
    await assert.rejects(() => store.getStripeBilling())
  }
  const invalid = { data: 'https://example.test/' }
  const { store } = setupStore(invalid, invalid)
  await assert.rejects(() => store.startStripeCheckout('5k-monthly'))
  await assert.rejects(() => store.openStripePortal())
})

void test('usage responses from a previous account cannot replace the current usage window', async () => {
  const held = Promise.withResolvers<undefined>()
  const stale = { user_id: 'previous', received_messages: 120 }
  const current = { user_id: 'current', received_messages: 0 }
  const { store } = setupStore(
    held.promise.then(() => ({ data: stale })),
    held.promise.then(() => ({ data: [stale] })),
    { data: current },
    { data: [current] },
  )
  const old = new AbortController()
  const previous = Promise.all([
    store.loadBillingUsage(old.signal),
    store.loadBillingUsageHistory(old.signal),
  ])
  old.abort()
  await Promise.all([store.loadBillingUsage(), store.loadBillingUsageHistory()])
  held.resolve(undefined)
  await previous
  assert.equal(store.billingUsage?.user_id, 'current')
  assert.equal(store.billingUsageHistory[0]?.user_id, 'current')
})

void test('subscription cancellation succeeds with an empty 204 response', async () => {
  const { store, calls } = setupStore(undefined)

  await assert.doesNotReject(() => store.cancelSubscription())
  assert.deepEqual(calls, [
    { path: '/v1/users/subscription', method: 'DELETE', body: undefined },
  ])
})

void test('subscription cancellation propagates API failures', async () => {
  const error = Object.assign(new Error('Cancellation failed'), {
    statusCode: 500,
  })
  const { store } = setupStore(error)

  await assert.rejects(
    () => store.cancelSubscription(),
    (caught) => caught === error,
  )
})
