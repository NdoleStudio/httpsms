import assert from 'node:assert/strict'
import { mock, test } from 'node:test'
import { createPinia, setActivePinia } from 'pinia'
import { ref } from 'vue'
import { useBillingStore } from './billing'

function setupStore(
  apiFetch: (
    ..._args: [
      string,
      { method?: string; body?: unknown; signal?: AbortSignal }?,
    ]
  ) => Promise<unknown>,
) {
  Object.assign(globalThis, {
    ref,
    useApi: () => ({ apiFetch }),
    useNotificationsStore: () => ({ addNotification: mock.fn() }),
  })
  setActivePinia(createPinia())
  return useBillingStore()
}

void test('Stripe billing uses the authenticated API with just the selected plan', async () => {
  const status = { enabled: true, portal: false, pending: false }
  const checkout = 'https://checkout.stripe.com/c/pay/cs_test_123#abc'
  const portal = 'https://billing.stripe.com/p/session/test_123'
  const calls: unknown[] = []
  const replies = [status, checkout, portal]
  const store = setupStore((path, options) => {
    calls.push([path, options?.method ?? 'GET', options?.body])
    return Promise.resolve({ data: replies.shift() })
  })
  assert.deepEqual(await store.getStripeBilling(), status)
  assert.equal(await store.startStripeCheckout('50k-monthly'), checkout)
  assert.equal(await store.openStripePortal(), portal)
  assert.deepEqual(calls, [
    ['/v1/billing/stripe', 'GET', undefined],
    ['/v1/billing/stripe/checkout', 'POST', { plan: '50k-monthly' }],
    ['/v1/billing/stripe/portal', 'POST', undefined],
  ])
})

void test('disabled Stripe can still report a reserved account', async () => {
  const data = { enabled: false, portal: false, pending: true }
  const store = setupStore(() => Promise.resolve({ data }))
  assert.deepEqual(await store.getStripeBilling(), data)
})

void test('Lemon portal redirects must use a trusted HTTPS destination', async () => {
  const portal = 'https://httpsms.lemonsqueezy.com/billing?signature=test'
  const store = setupStore(() => Promise.resolve({ data: portal }))
  assert.equal(await store.getSubscriptionUpdateLink(), portal)
  for (const data of [
    'http://httpsms.lemonsqueezy.com/',
    'https://notlemonsqueezy.com/',
  ]) {
    const invalid = setupStore(() => Promise.resolve({ data }))
    await assert.rejects(() => invalid.getSubscriptionUpdateLink())
  }
})

void test('aborted usage requests stop quietly while active failures propagate', async () => {
  const failure = new Error('offline')
  const store = setupStore(() => Promise.reject(failure))
  const signal = AbortSignal.abort()
  for (const load of [store.loadBillingUsage, store.loadBillingUsageHistory]) {
    await assert.doesNotReject(() => load(signal))
    await assert.rejects(() => load(), failure)
  }
})

void test('invalid billing responses never enable legacy checkout or redirect', async () => {
  for (const data of [
    {},
    { enabled: 'false', portal: false, pending: false },
    { enabled: false, portal: true, pending: false },
    { enabled: true, portal: false },
  ]) {
    const store = setupStore(() => Promise.resolve({ data }))
    await assert.rejects(() => store.getStripeBilling())
  }
  const store = setupStore(() =>
    Promise.resolve({ data: 'https://example.test/' }),
  )
  await assert.rejects(() => store.startStripeCheckout('pro-monthly'))
  await assert.rejects(() => store.openStripePortal())
})

void test('usage responses from a previous account cannot replace the current usage window', async () => {
  const held = Promise.withResolvers<undefined>()
  let user = 'previous'
  const store = setupStore(async (path) => {
    const usage = { user_id: user, received_messages: 120 }
    if (user === 'previous') await held.promise
    return { data: path.endsWith('history') ? [usage] : usage }
  })
  const old = new AbortController()
  const previous = Promise.all([
    store.loadBillingUsage(old.signal),
    store.loadBillingUsageHistory(old.signal),
  ])
  old.abort()
  user = 'current'
  await Promise.all([store.loadBillingUsage(), store.loadBillingUsageHistory()])
  held.resolve(undefined)
  await previous
  assert.equal(store.billingUsage?.user_id, 'current')
  assert.equal(store.billingUsageHistory[0]?.user_id, 'current')
})

void test('subscription cancellation succeeds with an empty 204 response', async () => {
  const calls: { path: string; method: string }[] = []
  const store = setupStore((path, options) => {
    assert.ok(options?.method)
    calls.push({ path, method: options.method })
    return Promise.resolve()
  })

  await assert.doesNotReject(() => store.cancelSubscription())
  assert.deepEqual(calls, [
    { path: '/v1/users/subscription', method: 'DELETE' },
  ])
})

void test('subscription cancellation propagates API failures', async () => {
  const error = Object.assign(new Error('Cancellation failed'), {
    statusCode: 500,
  })
  const store = setupStore(() => Promise.reject(error))

  await assert.rejects(
    () => store.cancelSubscription(),
    (caught) => caught === error,
  )
})
