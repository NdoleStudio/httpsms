import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import { mock, test } from 'node:test'
import { setImmediate } from 'node:timers/promises'
import { runInNewContext } from 'node:vm'
import ts from 'typescript'
import * as vue from 'vue'
import type { Component } from 'vue'
import { compileScript, parse } from 'vue/compiler-sfc'
import * as icons from '@mdi/js'
import * as countries from '../../utils/countries'
import * as apiError from '../../utils/api-error'
import * as blackFriday from '../../utils/black-friday'

function compile(id: string, source: string) {
  const { descriptor } = parse(source)
  assert.ok(descriptor.template, `Missing template for ${id}`)
  const compiled = compileScript(descriptor, {
    id,
    inlineTemplate: true,
  })
  const { outputText } = ts.transpileModule(compiled.content, {
    compilerOptions: {
      target: ts.ScriptTarget.ESNext,
      module: ts.ModuleKind.CommonJS,
    },
  })
  return { outputText, template: descriptor.template.content }
}

const page = compile(
  'billing',
  await readFile('app/pages/billing/index.vue', 'utf8'),
)
const selector = compile(
  'selector',
  await readFile('app/components/StripePlanSelector.vue', 'utf8'),
)
const banner = compile(
  'banner',
  await readFile('app/components/BlackFridayBanner.vue', 'utf8'),
)

interface RenderNode {
  type: string
  text: string
  props: Record<string, unknown>
  children: RenderNode[]
  parent: RenderNode | null
}

function node(type: string, text = ''): RenderNode {
  return { type, text, props: {}, children: [], parent: null }
}

function remove(child: RenderNode) {
  if (!child.parent) return
  child.parent.children.splice(child.parent.children.indexOf(child), 1)
  child.parent = null
}

const renderer = vue.createRenderer<RenderNode, RenderNode>({
  createElement: (type) => ({
    ...node(type),
    getBoundingClientRect: () => ({ height: 60 }),
  }),
  createText: (text) => node('#text', text),
  createComment: (text) => node('#comment', text),
  setText: (element, text) => {
    element.text = text
  },
  setElementText: (element, text) => {
    element.text = text
    element.children = []
  },
  patchProp: (element, key, _previous, value) => {
    element.props[key] = value
  },
  insert: (child, parent, anchor) => {
    remove(child)
    const index = anchor ? parent.children.indexOf(anchor) : -1
    parent.children.splice(index < 0 ? parent.children.length : index, 0, child)
    child.parent = parent
  },
  remove,
  parentNode: (element) => element.parent,
  nextSibling: (element) => {
    const siblings = element.parent?.children ?? []
    return siblings[siblings.indexOf(element) + 1] ?? null
  },
})

function text(element: RenderNode): string {
  if (element.type === '#comment') return ''
  return element.text + element.children.map(text).join('')
}

function find(
  element: RenderNode,
  predicate: (element: RenderNode) => boolean,
): RenderNode[] {
  return [
    ...(predicate(element) ? [element] : []),
    ...element.children.flatMap((child) => find(child, predicate)),
  ]
}

const disabled = {
  enabled: false,
  portal: false,
  pending: false,
  checkout: false,
}
const enabled = { ...disabled, enabled: true, checkout: true }
const portal = { ...enabled, portal: true, checkout: false }
const pending = { ...enabled, pending: true, checkout: false }
const free = { subscription_name: 'free', subscription_id: null }
const stripeInvoice = {
  id: 'in_paid',
  pdf: 'https://invoice.stripe.com/i/acct_test/in_paid/pdf?s=test',
  attributes: {
    created_at: '2026-12-01T00:00:00Z',
    status: 'paid',
    status_formatted: 'Paid',
    tax_formatted: '$1.00',
    total_formatted: '$11.00',
  },
}

function mountBilling(
  options: {
    banner?: boolean
    holdInitialLoad?: boolean
    user?: { subscription_name: string; subscription_id: string | null }
    stripe?: typeof enabled & { invoices?: boolean }
    query?: string
    accountReady?: Promise<void>
    getStatus?: () => Promise<typeof enabled>
    getStripeInvoices?: () => Promise<(typeof stripeInvoice)[]>
    checkout?: () => Promise<string>
  } = {},
) {
  const promotion = vue.reactive({
    active: false,
    code: 'BF2027',
    discountPercent: 25,
  })
  const notifications: { message: string; type: string }[] = []
  const checkoutCalls: string[] = []
  const location = {
    href: '',
    assign(url: string) {
      this.href = url
    },
  }
  const calls = {
    portal: 0,
    invoices: 0,
    loadUser: 0,
    accountSignal: undefined as AbortSignal | undefined,
    status: 0,
    usage: 0,
    history: 0,
  }
  const authStore = vue.reactive({
    user: {
      id: 'account-a',
      subscription_name: 'pro-monthly',
      subscription_id: '12345' as string | null,
      subscription_status: 'active',
      api_key: 'original-key',
      subscription_renews_at: '2027-01-01T00:00:00Z',
      subscription_ends_at: '2027-01-01T00:00:00Z',
      ...options.user,
    },
    authUser: { id: 'account-a' },
    authStateChanged: true,
    loadUser: (signal: AbortSignal) => {
      calls.loadUser++
      calls.accountSignal = signal
      return options.accountReady ?? Promise.resolve()
    },
  })
  let cancellationResponse: Partial<typeof authStore.user> = {}
  const billingStore = {
    billingUsage: null,
    billingUsageHistory: [],
    loadBillingUsage: () => {
      calls.usage++
      return options.holdInitialLoad
        ? Promise.withResolvers<never>().promise
        : Promise.resolve()
    },
    loadBillingUsageHistory: () => {
      calls.history++
      return Promise.resolve()
    },
    cancelSubscription: () => Promise.resolve(),
    getStripeBilling: () => {
      calls.status++
      return (
        options.getStatus?.() ?? Promise.resolve(options.stripe ?? disabled)
      )
    },
    startStripeCheckout: (plan: string) => {
      checkoutCalls.push(plan)
      return (
        options.checkout?.() ??
        Promise.resolve('https://checkout.stripe.com/c/pay/cs_test_123')
      )
    },
    openStripePortal: () => {
      calls.portal++
      return Promise.resolve('https://billing.stripe.com/p/session/test_123')
    },
    getStripeInvoices: options.getStripeInvoices ?? (() => Promise.resolve([])),
    indexSubscriptionPayments: () => {
      calls.invoices++
      return Promise.resolve({ data: [] })
    },
  }
  const imports: Record<string, unknown> = {
    vue,
    '#imports': {
      useRoute: () => ({ name: 'billing', query: { stripe: options.query } }),
    },
    '~/stores/billing': { useBillingStore: () => billingStore },
    '@mdi/js': icons,
    '~/utils/countries': countries,
    '~/utils/api-error': apiError,
    '~/utils/black-friday': blackFriday,
  }
  const globals = {
    require: (name: string) => {
      assert.ok(name in imports, `Unexpected import: ${name}`)
      return imports[name]
    },
    console,
    onBeforeUnmount: vue.onBeforeUnmount,
    definePageMeta: () => {},
    useHead: () => {},
    useRoute: () => ({ name: 'billing', query: { stripe: options.query } }),
    useCookie: () => vue.ref(false),
    useTemplateRef: vue.useTemplateRef,
    ResizeObserver: class {
      observe = mock.fn()
      disconnect = mock.fn()
    },
    window: { location },
    useRuntimeConfig: () => ({
      public: {
        checkoutUrl: 'https://checkout.example.test',
        enterpriseCheckoutUrl: 'https://checkout.example.test/enterprise',
      },
    }),
    useVDisplay: () => ({ lgAndUp: false }),
    useAuthStore: () => authStore,
    useBillingStore: () => billingStore,
    useApi: () => ({
      apiFetch: async () => ({
        data: {
          ...authStore.user,
          ...cancellationResponse,
          api_key: 'response-key',
        },
      }),
    }),
    useBlackFridayStore: () => promotion,
    useNotificationsStore: () => ({
      addNotification: (notification: { message: string; type: string }) =>
        notifications.push(notification),
    }),
    useFilters: () => ({
      formatDecimal: String,
      formatTimestamp: String,
    }),
    Date,
    setTimeout,
    clearTimeout,
    AbortController,
    URL,
  }
  const component = (code: string) =>
    runInNewContext(`${code}\nexports.default`, {
      ...globals,
      exports: {},
    }) as Component
  const app = renderer.createApp(
    component(options.banner ? banner.outputText : page.outputText),
  )
  const names = new Set(
    [
      ...(page.template + selector.template + banner.template).matchAll(
        /<([A-Z]\w*|v-[\w-]+)/g,
      ),
    ].map((match) => match[0].slice(1)),
  )
  names.delete('StripePlanSelector')
  app.component('StripePlanSelector', component(selector.outputText))
  names.delete('VDialog')
  names.add('v-code')
  for (const name of names) {
    app.component(
      name,
      vue.defineComponent({
        inheritAttrs: false,
        setup:
          (_props, { attrs, slots }) =>
          () =>
            vue.h(name, attrs, slots.default?.()),
      }),
    )
  }
  app.component(
    'VDialog',
    vue.defineComponent({
      props: { modelValue: Boolean, persistent: Boolean },
      emits: ['update:modelValue'],
      setup:
        (props, { slots, emit }) =>
        () =>
          vue.h('VDialog', { ...props }, [
            slots.activator?.({
              props: { onClick: () => emit('update:modelValue', true) },
            }),
            props.modelValue ? slots.default?.() : null,
          ]),
    }),
  )
  const root = node('root')
  app.mount(root)
  return {
    app,
    root,
    authStore,
    billingStore,
    calls,
    checkoutCalls,
    location,
    notifications,
    promotion,
    confirmCancellation: (
      response: Partial<typeof authStore.user> = {
        subscription_status: 'cancelled',
      },
    ) => {
      cancellationResponse = response
    },
  }
}

function buttons(root: RenderNode, label: string) {
  return find(
    root,
    (element) => element.type === 'VBtn' && text(element).trim() === label,
  )
}

function click(button: RenderNode | undefined) {
  assert.ok(button, 'Expected a rendered button')
  const handler = button.props.onClick
  assert.ok(typeof handler === 'function')
  return Promise.resolve(handler())
}

async function choose(
  root: RenderNode,
  control: string,
  value: number | boolean,
) {
  const inputs = find(root, (el) => el.type === control)
  assert.equal(inputs.length, 1)
  const change = inputs[0]?.props['onUpdate:modelValue']
  assert.ok(typeof change === 'function')
  change(value)
  await vue.nextTick()
}

void test('one picker sends each recurring plan, never a stale yearly choice, and allows retry', async (t) => {
  const { app, root, checkoutCalls, promotion } = mountBilling({
    user: free,
    stripe: enabled,
    checkout: () =>
      Promise.reject(
        Object.assign(new Error('Checkout failed'), {
          data: { message: 'Please retry checkout' },
        }),
      ),
  })
  t.after(() => {
    app.unmount()
  })
  promotion.active = true
  await setImmediate()
  assert.doesNotMatch(text(root), /Enterprise Plan|BF2027/)
  assert.equal(find(root, (el) => !!el.props.href).length, 0)
  assert.match(text(root), /\$10\/month/)
  assert.equal(buttons(root, 'Continue to Stripe').length, 1)
  for (const [allowance, period, id, price] of [
    [5000, 'monthly', '5k-monthly', '$10/month'],
    [5000, 'yearly', '5k-yearly', '$100/year'],
    [10000, 'monthly', '10k-monthly', '$20/month'],
    [10000, 'yearly', '10k-yearly', '$200/year'],
    [20000, 'monthly', '20k-monthly', '$35/month'],
    [20000, 'yearly', '20k-yearly', '$350/year'],
    [50000, null, '50k-monthly', '$89/month'],
    [100000, null, '100k-monthly', '$175/month'],
    [200000, null, '200k-monthly', '$350/month'],
  ] as const) {
    await choose(root, 'VSelect', allowance)
    if (period) await choose(root, 'VSwitch', period === 'yearly')
    const toggle = find(root, (el) => el.type === 'VSwitch')[0]
    assert.equal(toggle?.props.modelValue, period === 'yearly')
    assert.equal(toggle?.props.disabled, period === null)
    if (period) {
      assert.match(text(root), /2 months free/)
    } else {
      assert.match(text(root), /Monthly only/)
      assert.doesNotMatch(text(root), /2 months free/)
    }
    assert.deepEqual(text(root).match(/\$\d+\/\w+/g), [price])
    assert.ok(text(root).includes(`${allowance / 1000}k plan`))
    await click(buttons(root, 'Continue to Stripe')[0])
    await setImmediate()
    assert.equal(checkoutCalls.at(-1), id)
    assert.match(text(root), /Please retry checkout/)
  }
})

void test('cancel return leaves checkout available; Upgrade and Continue share a submission lock', async (t) => {
  const { app, root, checkoutCalls, location, calls } = mountBilling({
    user: free,
    stripe: enabled,
    query: 'cancel',
  })
  t.after(() => {
    app.unmount()
  })
  await setImmediate()
  assert.equal(buttons(root, 'Continue to Stripe').length, 1)
  await choose(root, 'VSwitch', true)
  await choose(root, 'VSelect', 50000)
  void click(buttons(root, 'Upgrade Plan')[0])
  void click(buttons(root, 'Continue to Stripe')[0])
  await setImmediate()
  assert.deepEqual(checkoutCalls, ['50k-monthly'])
  assert.equal(location.href, 'https://checkout.stripe.com/c/pay/cs_test_123')
  assert.equal(calls.loadUser, 1)
})

void test('current and former Stripe customers get direct invoice downloads without legacy actions', async (t) => {
  for (const user of [
    free,
    { subscription_name: '5k-monthly', subscription_id: 'sub_active' },
  ]) {
    const { app, root, calls, location } = mountBilling({
      user,
      stripe: portal,
      getStripeInvoices: () => Promise.resolve([stripeInvoice]),
    })
    t.after(() => {
      app.unmount()
    })
    await setImmediate()
    assert.equal(calls.invoices, 0)
    assert.match(text(root), /Subscription Payments.*Paid.*\$11\.00/)
    assert.match(text(root), /Tax: \$1\.00/)
    const [download] = buttons(root, 'Download Invoice')
    assert.ok(download)
    assert.equal(download.props.href, stripeInvoice.pdf)
    assert.equal(download.props.rel, 'noopener noreferrer')
    assert.doesNotMatch(
      text(root),
      /Cancel Plan|Update Plan|Upgrade Plan|Lemon Squeezy|Continue to Stripe/,
    )
    assert.equal(find(root, (el) => el.type === 'VDialog').length, 0)
    assert.equal(buttons(root, 'Manage billing').length, 1)
    void click(buttons(root, 'Manage billing')[0])
    void click(buttons(root, 'Manage billing')[0])
    await setImmediate()
    assert.equal(calls.portal, 1)
    assert.equal(location.href, 'https://billing.stripe.com/p/session/test_123')
  }
})

void test('a Lemon subscriber retains Stripe downloads without gaining Stripe management', async (t) => {
  const { app, root, billingStore } = mountBilling({
    stripe: { ...disabled, invoices: true },
    getStripeInvoices: () => Promise.resolve([stripeInvoice]),
  })
  t.after(() => {
    app.unmount()
  })
  Object.assign(billingStore, {
    indexSubscriptionPayments: () =>
      Promise.resolve({
        data: [
          {
            id: '12345',
            attributes: {
              ...stripeInvoice.attributes,
              total_formatted: '$20.00',
            },
          },
        ],
      }),
  })
  await setImmediate()
  assert.equal(buttons(root, 'Manage billing').length, 0)
  assert.equal(buttons(root, 'Download Invoice').length, 1)
  await click(buttons(root, 'Invoice')[0])
  await vue.nextTick()
  assert.match(text(root), /Create an invoice for your\s*\$20\.00/)
})

void test('a failed Stripe invoice request stays visible and retries only invoices', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  let attempts = 0
  const { app, root, calls } = mountBilling({
    user: { subscription_name: '5k-monthly', subscription_id: 'sub_active' },
    stripe: portal,
    query: 'portal',
    getStripeInvoices: () =>
      ++attempts === 1
        ? Promise.reject(new Error('offline'))
        : Promise.resolve([stripeInvoice]),
  })
  t.after(() => {
    app.unmount()
  })
  await setImmediate()
  assert.match(
    text(root),
    /Subscription Payments.*Could not load your invoices/,
  )
  assert.equal(buttons(root, 'Manage billing').length, 1)
  t.mock.timers.tick(2000)
  await setImmediate()
  assert.equal(attempts, 1)
  const statusRequests = calls.status
  await click(buttons(root, 'Retry')[0])
  await setImmediate()
  assert.equal(calls.status, statusRequests)
  assert.equal(calls.usage, 1)
  assert.equal(buttons(root, 'Retry').length, 0)
  assert.doesNotMatch(text(root), /Could not load your invoices/)
  assert.equal(buttons(root, 'Download Invoice').length, 1)
})

void test('a free account without a stored plan name can check out', async (t) => {
  const { app, root, checkoutCalls } = mountBilling({
    user: { ...free, subscription_name: '' },
    stripe: enabled,
  })
  t.after(() => {
    app.unmount()
  })
  await setImmediate()
  await click(buttons(root, 'Continue to Stripe')[0])
  assert.deepEqual(checkoutCalls, ['5k-monthly'])
})

void test('existing Lemon subscriptions keep their original plan names', async (t) => {
  const { app, root } = mountBilling({
    user: { subscription_name: 'ultra-yearly', subscription_id: '12345' },
  })
  t.after(() => {
    app.unmount()
  })
  await setImmediate()
  assert.match(text(root), /Ultra - Yearly/)
  assert.equal(buttons(root, 'Update Plan').length, 1)
})

void test('a former Stripe customer can retrieve invoices and buy again', async (t) => {
  const { app, root, checkoutCalls } = mountBilling({
    user: free,
    stripe: { ...portal, checkout: true },
  })
  t.after(() => {
    app.unmount()
  })
  await setImmediate()
  assert.equal(buttons(root, 'Manage billing').length, 1)
  assert.equal(buttons(root, 'Continue to Stripe').length, 1)
  await click(buttons(root, 'Upgrade Plan')[0])
  assert.deepEqual(checkoutCalls, ['5k-monthly'])
})

void test('portal return polls paid accounts for delayed changes without claiming a payment is pending', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const { app, root, calls, authStore } = mountBilling({
    user: { subscription_name: '5k-monthly', subscription_id: 'sub_paid' },
    stripe: portal,
    query: 'portal',
  })
  t.after(() => {
    app.unmount()
  })
  await setImmediate()
  assert.doesNotMatch(text(root), /pending/i)
  authStore.loadUser = () => {
    calls.loadUser++
    authStore.user.subscription_name = '10k-monthly'
    return Promise.resolve()
  }
  for (let i = 0; i < 10; i++) {
    t.mock.timers.tick(2000)
    await setImmediate()
  }
  assert.match(text(root), /10k - Monthly.*Manage billing/)
  assert.match(text(root), /base price.*\$20/i)
  assert.doesNotMatch(text(root), /pending|Your next bill/i)
  assert.equal(calls.loadUser, calls.status)
  assert.equal(calls.usage, 1)
  const total = calls.status
  t.mock.timers.tick(20000)
  await setImmediate()
  assert.equal(calls.status, total)
})

void test('a failed account load notifies a Lemon subscriber and allows retry', async (t) => {
  const { app, root, calls, authStore, notifications } = mountBilling({
    accountReady: Promise.reject(new Error('offline')),
  })
  t.after(() => {
    app.unmount()
  })
  await setImmediate()
  assert.equal(notifications[0]?.type, 'error')
  assert.equal(calls.status + calls.usage + calls.invoices, 0)
  authStore.loadUser = () => Promise.resolve()
  await click(buttons(root, 'Retry')[0])
  await setImmediate()
  assert.equal(calls.invoices, 1)
  assert.equal(calls.usage, 1)
})

void test('billing requests wait for account creation and stop on unmount', async () => {
  const account = Promise.withResolvers<undefined>()
  const { app, calls } = mountBilling({ accountReady: account.promise })
  await setImmediate()
  assert.equal(calls.status + calls.usage + calls.history, 0)
  app.unmount()
  account.resolve(undefined)
  await setImmediate()
  assert.equal(calls.accountSignal?.aborted, true)
  assert.equal(calls.status + calls.usage + calls.history, 0)
})

void test('disabled Stripe blocks legacy checkout only while a reservation remains', async (t) => {
  const { app, root, billingStore } = mountBilling({
    user: free,
    stripe: { ...disabled, pending: true },
  })
  t.after(() => {
    app.unmount()
  })
  await setImmediate()
  assert.doesNotMatch(
    text(root),
    /Upgrade Plan|Enterprise Plan|Continue to Stripe/,
  )
  assert.equal(find(root, (el) => !!el.props.href).length, 0)
  assert.match(text(root), /unresolved Stripe reservation/i)
  assert.doesNotMatch(text(root), /sandbox/i)
  billingStore.getStripeBilling = () => Promise.resolve(disabled)
  await click(buttons(root, 'Check status')[0])
  await setImmediate()
  assert.match(text(root), /Enterprise Plan/)
})

void test('the Black Friday banner waits for confirmed legacy checkout for the current free account', async (t) => {
  const { app, root, authStore, billingStore, calls, promotion } = mountBilling(
    {
      banner: true,
      user: free,
      stripe: enabled,
    },
  )
  t.after(() => {
    app.unmount()
  })
  assert.equal(calls.status, 0)
  promotion.active = true
  await setImmediate()
  assert.doesNotMatch(text(root), /BF2027/)
  billingStore.getStripeBilling = () => Promise.resolve(disabled)
  authStore.authUser.id = authStore.user.id = 'legacy'
  await setImmediate()
  assert.match(text(root), /BF2027/)
  billingStore.getStripeBilling = () =>
    Promise.resolve({ ...disabled, pending: true })
  authStore.authUser.id = authStore.user.id = 'reserved'
  await setImmediate()
  assert.doesNotMatch(text(root), /BF2027/)
})

void test('disabled Stripe subscription IDs never reach Lemon; legacy and lifetime invoices are preserved', async (t) => {
  for (const [name, id, invoices] of [
    ['5k-monthly', 'sub_disabled', 0],
    ['pro-monthly', '12345', 1],
    ['pro-lifetime', '54321', 1],
  ] as const) {
    const { app, root, calls } = mountBilling({
      user: { subscription_name: name, subscription_id: id },
    })
    t.after(() => {
      app.unmount()
    })
    await setImmediate()
    assert.equal(calls.invoices, invoices)
    assert.equal(text(root).includes('Lemon Squeezy'), !!invoices)
    assert.doesNotMatch(
      text(root),
      /Continue to Stripe|Manage billing|Upgrade Plan/,
    )
    assert.equal(buttons(root, 'Update Plan').length, id === '12345' ? 1 : 0)
    assert.equal(buttons(root, 'Cancel Plan').length, id === '12345' ? 1 : 0)
  }
})

void test('late invoices cannot replace payment history for a newer subscription', async (t) => {
  const { app, root, authStore, billingStore } = mountBilling()
  t.after(() => {
    app.unmount()
  })
  const first = Promise.withResolvers<{ data: unknown[] }>()
  const invoice = (id: string) => ({
    data: [{ id, attributes: { status: 'paid', total_formatted: id } }],
  })
  Object.assign(billingStore, {
    indexSubscriptionPayments: () =>
      authStore.user.subscription_id === '12345'
        ? first.promise
        : Promise.resolve(invoice('current-invoice')),
  })
  await setImmediate()
  authStore.user.subscription_id = '67890'
  await setImmediate()
  assert.match(text(root), /current-invoice/)
  first.resolve(invoice('stale-invoice'))
  await setImmediate()
  assert.doesNotMatch(text(root), /stale-invoice/)
  assert.match(text(root), /current-invoice/)
})

void test('a failed Stripe status check preserves Lemon management but blocks new checkout', async (t) => {
  const { app, root, calls, authStore } = mountBilling({
    getStatus: () => Promise.reject(new Error('offline')),
  })
  t.after(() => {
    app.unmount()
  })
  await setImmediate()
  assert.equal(buttons(root, 'Update Plan').length, 1)
  assert.equal(buttons(root, 'Cancel Plan').length, 1)
  assert.equal(calls.invoices, 1)
  assert.match(text(root), /Lemon Squeezy/)
  authStore.user.subscription_status = 'cancelled'
  await setImmediate()
  assert.equal(buttons(root, 'Upgrade Plan').length, 0)
  assert.equal(buttons(root, 'Retry').length, 1)
})

void test('loading or failed provider checks hide checkout until a successful retry', async (t) => {
  const { app, root, billingStore } = mountBilling({
    user: free,
    getStatus: () => Promise.reject(new Error('offline')),
  })
  t.after(() => {
    app.unmount()
  })
  assert.doesNotMatch(
    text(root),
    /Upgrade Plan|Enterprise Plan|Continue to Stripe/,
  )
  await setImmediate()
  assert.doesNotMatch(
    text(root),
    /Upgrade Plan|Enterprise Plan|Continue to Stripe/,
  )
  assert.equal(buttons(root, 'Retry')[0]?.type, 'VBtn')
  billingStore.getStripeBilling = () => Promise.resolve(enabled)
  await click(buttons(root, 'Retry')[0])
  await setImmediate()
  assert.equal(buttons(root, 'Continue to Stripe').length, 1)
})

void test('success return polls both reports for a bounded time and lets a released payment retry checkout', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout', 'Date'], now: 0 })
  const { app, root, calls, authStore } = mountBilling({
    user: free,
    stripe: enabled,
    query: 'success',
  })
  t.after(() => {
    app.unmount()
  })
  await setImmediate()
  assert.match(text(root), /pending/i)
  for (let i = 0; i < 15; i++) {
    t.mock.timers.tick(1000)
    await setImmediate()
  }
  assert.ok(calls.loadUser > 1 && calls.loadUser <= 11)
  assert.equal(calls.loadUser, calls.status)
  const total = calls.status
  t.mock.timers.tick(10000)
  await setImmediate()
  assert.equal(calls.status, total)
  assert.doesNotMatch(text(root), /pending|Your next bill|Enterprise Plan/i)
  assert.equal(buttons(root, 'Continue to Stripe').length, 1)
  assert.equal(authStore.user.subscription_name, 'free')
})

void test('unresolved payments stay blocked after the last poll and can be checked again after release', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const { app, root, billingStore, checkoutCalls } = mountBilling({
    user: free,
    stripe: pending,
    query: 'success',
  })
  t.after(() => {
    app.unmount()
  })
  await setImmediate()
  for (let i = 0; i < 10; i++) {
    t.mock.timers.tick(2000)
    await setImmediate()
  }
  assert.match(text(root), /pending/i)
  assert.doesNotMatch(text(root), /Continue to Stripe|Upgrade Plan/)
  billingStore.getStripeBilling = () => Promise.resolve(enabled)
  assert.equal(buttons(root, 'Check status').length, 1)
  await click(buttons(root, 'Check status')[0])
  await setImmediate()
  assert.doesNotMatch(text(root), /pending|Enterprise Plan/i)
  await click(buttons(root, 'Continue to Stripe')[0])
  assert.deepEqual(checkoutCalls, ['5k-monthly'])
})

void test('pending blocks checkout until the refreshed user and provider confirm payment', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const { app, root, calls, authStore, billingStore } = mountBilling({
    user: free,
    stripe: pending,
    query: 'success',
  })
  t.after(() => {
    app.unmount()
  })
  await setImmediate()
  assert.match(text(root), /pending/i)
  assert.doesNotMatch(text(root), /Continue to Stripe|Upgrade Plan/)
  billingStore.getStripeBilling = () => Promise.resolve(portal)
  authStore.loadUser = () => {
    authStore.user.subscription_name = '10k-yearly'
    authStore.user.subscription_id = 'sub_paid'
    return Promise.resolve()
  }
  t.mock.timers.tick(2000)
  await setImmediate()
  assert.match(text(root), /10k - Yearly.*Manage billing/)
  assert.doesNotMatch(text(root), /pending/i)
  assert.equal(calls.invoices, 0)
})

void test('a new account cannot inherit a pending redirect or previous provider', async (t) => {
  const checkout = Promise.withResolvers<string>()
  const { app, root, location, authStore, billingStore } = mountBilling({
    user: free,
    stripe: enabled,
    checkout: () => checkout.promise,
  })
  t.after(() => {
    app.unmount()
  })
  await setImmediate()
  assert.equal(buttons(root, 'Continue to Stripe').length, 1)
  void click(buttons(root, 'Continue to Stripe')[0])
  billingStore.getStripeBilling = () => Promise.resolve(disabled)
  authStore.authUser.id = 'account-b'
  await vue.nextTick()
  assert.doesNotMatch(text(root), /Upgrade Plan|Continue to Stripe/)
  authStore.user = { ...authStore.user, id: 'account-b' }
  checkout.resolve('https://checkout.stripe.com/c/pay/old')
  await setImmediate()
  assert.equal(location.href, '')
  assert.match(text(root), /Enterprise Plan/)
})

void test('an old provider response cannot override the new account or show its usage', async (t) => {
  const status = Promise.withResolvers<typeof disabled>()
  const { app, root, authStore, billingStore } = mountBilling({
    user: free,
    getStatus: () => status.promise,
  })
  t.after(() => {
    app.unmount()
  })
  await setImmediate()
  Object.assign(billingStore, {
    billingUsage: {
      user_id: 'account-a',
      sent_messages: 111,
      received_messages: 9,
    },
    billingUsageHistory: [{ user_id: 'account-a', sent_messages: 9231 }],
  })
  billingStore.getStripeBilling = () => Promise.resolve(enabled)
  authStore.authUser.id = 'account-b'
  authStore.user.id = 'account-b'
  await setImmediate()
  status.resolve(disabled)
  await setImmediate()
  assert.match(text(root), /Continue to Stripe/)
  assert.doesNotMatch(text(root), /Enterprise Plan|120\/200|9231/)
})

void test('a late provider result cannot restore Lemon checkout after the subscription changes', async (t) => {
  const old = Promise.withResolvers<typeof disabled>()
  const { app, root, authStore, billingStore } = mountBilling({
    getStatus: () => old.promise,
  })
  t.after(() => {
    app.unmount()
  })
  await setImmediate()
  billingStore.getStripeBilling = () => Promise.resolve(enabled)
  authStore.user = { ...authStore.user, ...free }
  await setImmediate()
  old.resolve(disabled)
  await setImmediate()
  assert.match(text(root), /Continue to Stripe/)
  assert.doesNotMatch(text(root), /Enterprise Plan/)
})

void test('a session cannot redirect after the user is cleared during reauthentication', async (t) => {
  const checkout = Promise.withResolvers<string>()
  const { app, root, authStore, location, billingStore } = mountBilling({
    user: free,
    stripe: enabled,
    checkout: () => checkout.promise,
  })
  t.after(() => {
    app.unmount()
  })
  await setImmediate()
  void click(buttons(root, 'Continue to Stripe')[0])
  Object.assign(billingStore, {
    billingUsageHistory: [{ sent_messages: 9231 }],
  })
  Object.assign(authStore, { user: null })
  checkout.resolve('https://checkout.stripe.com/c/pay/old')
  await setImmediate()
  assert.equal(location.href, '')
  assert.doesNotMatch(text(root), /Continue to Stripe|9231/)
})

void test('success continues refreshing when the paid user arrives ahead of portal status', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const { app, root, calls, billingStore } = mountBilling({
    user: { subscription_name: '5k-monthly', subscription_id: 'sub_new' },
    stripe: enabled,
    query: 'success',
  })
  t.after(() => {
    app.unmount()
  })
  await setImmediate()
  billingStore.getStripeBilling = () => Promise.resolve(portal)
  t.mock.timers.tick(2000)
  await setImmediate()
  assert.match(text(root), /Manage billing/)
  assert.equal(calls.invoices, 0)
})

void test('configured promotion updates the yearly price, code, and checkout links together', async () => {
  const { app, root, authStore, promotion } = mountBilling()
  try {
    await setImmediate()
    authStore.user.subscription_name = 'free'
    promotion.active = true
    await setImmediate()
    assert.match(text(root), /\$75\/year.*BF2027/)
    const checkoutLinks = () =>
      find(
        root,
        (element) =>
          element.type === 'VCard' && typeof element.props.href === 'string',
      )
    assert.equal(checkoutLinks().length, 2)
    for (const link of checkoutLinks()) {
      assert.equal(
        new URL(String(link.props.href)).searchParams.get(
          'checkout[discount_code]',
        ),
        'BF2027',
      )
    }
    promotion.active = false
    await vue.nextTick()
    assert.doesNotMatch(text(root), /\$75\/year|BF2027/)
    for (const link of checkoutLinks()) {
      assert.equal(
        new URL(String(link.props.href)).searchParams.has(
          'checkout[discount_code]',
        ),
        false,
      )
    }
  } finally {
    app.unmount()
  }
})

void test('the mounted billing page keeps the dialog persistent, then renders pending and confirmed plan cards', async (context) => {
  context.mock.timers.enable({ apis: ['Date', 'setTimeout'], now: 0 })
  const { app, root, authStore, notifications } = mountBilling()
  try {
    await setImmediate()
    await click(buttons(root, 'Cancel Plan')[0])
    await vue.nextTick()
    const cancellation = click(buttons(root, 'Cancel Plan').at(-1))
    await setImmediate()

    const dialog = find(
      root,
      (element) =>
        element.type === 'VDialog' && element.props.modelValue === true,
    )[0]
    assert.ok(dialog)
    assert.equal(dialog.props.persistent, true)
    assert.equal(buttons(root, 'Keep Subscription')[0]?.props.disabled, true)
    assert.equal(notifications.length, 0)

    context.mock.timers.tick(10000)
    await cancellation
    await vue.nextTick()

    assert.match(text(root), /Cancellation in progress.*still updating/)
    assert.equal(buttons(root, 'Cancel Plan').length, 0)
    assert.equal(buttons(root, 'Update Plan').length, 0)
    assert.equal(notifications.length, 1)

    authStore.user.subscription_status = 'cancelled'
    await setImmediate()
    assert.doesNotMatch(text(root), /still updating/)
    assert.match(text(root), /You will be downgraded/)
    assert.ok(buttons(root, 'Upgrade Plan').length > 0)

    authStore.user.subscription_name = 'free'
    authStore.user.subscription_status = 'expired'
    await setImmediate()
    assert.doesNotMatch(text(root), /still updating|Your next bill/)
    assert.equal(buttons(root, 'Cancel Plan').length, 0)
    assert.ok(buttons(root, 'Upgrade Plan').length > 0)
  } finally {
    app.unmount()
    context.mock.timers.reset()
  }
})

void test('unrelated billing loading does not lock the cancellation dialog', async () => {
  const { app, root } = mountBilling({ holdInitialLoad: true })
  try {
    await setImmediate()
    await click(buttons(root, 'Cancel Plan')[0])
    await vue.nextTick()

    const dialog = find(
      root,
      (element) =>
        element.type === 'VDialog' && element.props.modelValue === true,
    )[0]
    assert.ok(dialog)
    assert.equal(dialog.props.persistent, false)
    assert.equal(buttons(root, 'Keep Subscription')[0]?.props.disabled, false)
  } finally {
    app.unmount()
  }
})

void test('a confirmed free cancellation clears the paid card until a replacement subscription arrives', async (t) => {
  const { app, root, authStore, billingStore, confirmCancellation } =
    mountBilling()
  t.after(() => {
    app.unmount()
  })
  await setImmediate()
  await click(buttons(root, 'Cancel Plan')[0])
  await vue.nextTick()
  const status = Promise.withResolvers<typeof enabled>()
  billingStore.getStripeBilling = () => status.promise
  confirmCancellation({ ...free, subscription_status: 'expired' })
  const cancel = click(buttons(root, 'Cancel Plan').at(-1))
  await setImmediate()
  assert.match(text(root), /Free.*0\/200 messages/)
  assert.doesNotMatch(
    text(root),
    /Your next bill|Cancel Plan|Update Plan|Subscription Payments|Upgrade Plan|Enterprise Plan|Continue to Stripe/,
  )
  status.resolve(enabled)
  await cancel
  await setImmediate()
  assert.match(text(root), /Continue to Stripe/)
  assert.doesNotMatch(text(root), /Enterprise Plan/)
  assert.equal(authStore.user.subscription_id, '12345')

  authStore.user = {
    ...authStore.user,
    subscription_id: 'sub_new',
    subscription_name: '10k-monthly',
  }
  await vue.nextTick()
  assert.match(text(root), /10k - Monthly/)
  assert.doesNotMatch(text(root), /Upgrade Plan|Cancel Plan|Enterprise Plan/)
})

void test('a late free cancellation cannot displace a replacement on the same account', async (t) => {
  const { app, root, authStore, confirmCancellation, notifications } =
    mountBilling()
  t.after(() => {
    app.unmount()
  })
  await setImmediate()
  await click(buttons(root, 'Cancel Plan')[0])
  await vue.nextTick()
  confirmCancellation({ ...free, subscription_status: 'expired' })
  const cancel = click(buttons(root, 'Cancel Plan').at(-1))
  authStore.user = {
    ...authStore.user,
    subscription_id: '67890',
    subscription_name: 'ultra-monthly',
  }
  await cancel
  await vue.nextTick()
  assert.match(text(root), /Ultra - Monthly/)
  assert.doesNotMatch(text(root), /Upgrade Plan|Cancellation in progress/)
  assert.equal(notifications.length, 0)
})

void test('confirmed cancellation updates the mounted billing card without modifying auth state', async () => {
  const { app, root, authStore, notifications, confirmCancellation } =
    mountBilling()
  try {
    await setImmediate()
    await click(buttons(root, 'Cancel Plan')[0])
    await vue.nextTick()
    confirmCancellation()
    await click(buttons(root, 'Cancel Plan').at(-1))
    await vue.nextTick()

    assert.match(text(root), /You will be downgraded/)
    assert.equal(buttons(root, 'Cancel Plan').length, 0)
    assert.equal(authStore.user.subscription_status, 'active')
    assert.equal(authStore.user.api_key, 'original-key')
    assert.equal(notifications.length, 1)
    assert.equal(notifications[0]?.type, 'success')

    authStore.user = {
      ...authStore.user,
      subscription_status: 'active',
    }
    await vue.nextTick()
    assert.match(text(root), /You will be downgraded/)
    assert.equal(buttons(root, 'Cancel Plan').length, 0)

    authStore.user = {
      ...authStore.user,
      subscription_name: 'free',
      subscription_status: 'expired',
    }
    await setImmediate()
    assert.doesNotMatch(text(root), /You will be downgraded/)
    assert.equal(buttons(root, 'Cancel Plan').length, 0)
    assert.ok(buttons(root, 'Upgrade Plan').length > 0)

    authStore.authUser.id = 'account-b'
    authStore.user = {
      ...authStore.user,
      id: 'account-b',
      subscription_name: 'pro-monthly',
      subscription_status: 'active',
    }
    await setImmediate()
    assert.doesNotMatch(text(root), /You will be downgraded/)
    assert.ok(buttons(root, 'Cancel Plan').length > 0)
  } finally {
    app.unmount()
  }
})
