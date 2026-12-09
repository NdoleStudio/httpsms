import assert from 'node:assert/strict'
import { test } from 'node:test'
import { createPinia, disposePinia, setActivePinia } from 'pinia'
import { computed } from 'vue'
import {
  getBlackFridayCheckoutUrl,
  type BlackFridayConfig,
} from '../utils/black-friday'
import { useBlackFridayStore } from './blackFriday'

const campaign: BlackFridayConfig = {
  startDate: '2027-11-26T00:00:00Z',
  endDate: '2027-12-01T00:00:00Z',
  code: 'BF2027',
  discountPercent: 40,
}

function setup(config = campaign) {
  Object.assign(globalThis, {
    useRuntimeConfig: () => ({ public: { blackFriday: config } }),
  })
  const pinia = createPinia()
  setActivePinia(pinia)
  return { pinia, promotion: useBlackFridayStore() }
}

void test('activates at the configured start and expires cached offers and checkout links together', (t) => {
  t.mock.timers.enable({
    apis: ['Date', 'setInterval'],
    now: new Date('2027-11-25T23:59:59Z'),
  })
  const { pinia, promotion } = setup()
  t.after(() => disposePinia(pinia))
  const link = computed(
    () =>
      new URL(
        getBlackFridayCheckoutUrl(
          new URL('https://store.lemonsqueezy.com/buy/pro'),
          'free',
          promotion.active,
          promotion.code,
        ),
      ),
  )
  assert.equal(promotion.active, false)
  assert.equal(promotion.countdown, null)
  assert.equal(link.value.searchParams.has('checkout[discount_code]'), false)
  t.mock.timers.tick(1000)
  assert.equal(promotion.active, true)
  assert.equal(promotion.countdown, '5 Days 00:00:00')
  assert.equal(link.value.searchParams.get('checkout[discount_code]'), 'BF2027')
  t.mock.timers.setTime(Date.parse('2027-11-30T23:59:59Z'))
  t.mock.timers.tick(1000)
  assert.equal(promotion.active, false)
  assert.equal(promotion.countdown, null)
  assert.equal(link.value.searchParams.has('checkout[discount_code]'), false)
})

void test('empty configuration disables the campaign', (t) => {
  const { pinia, promotion } = setup({
    ...campaign,
    startDate: '',
    endDate: '',
    code: '',
  })
  t.after(() => disposePinia(pinia))
  assert.equal(promotion.active, false)
  assert.equal(promotion.countdown, null)
})

void test('rejects partial, invalid, reversed, or timezone-less campaign configuration', () => {
  for (const change of [
    { code: '' },
    { startDate: 'invalid' },
    { endDate: campaign.startDate },
    { startDate: '2027-11-26T00:00:00' },
    { discountPercent: 100 },
  ]) {
    assert.throws(
      () => setup({ ...campaign, ...change }),
      /Invalid blackFriday config/,
    )
  }
})

void test('dismissal is scoped to the campaign and the clock stops when disposed', (t) => {
  t.mock.timers.enable({
    apis: ['Date', 'setInterval'],
    now: new Date('2027-11-25T23:59:59Z'),
  })
  const first = setup()
  first.promotion.$dispose()
  t.mock.timers.tick(1000)
  assert.equal(first.promotion.active, false)
  const second = setup({ ...campaign, code: 'NEWCODE' })
  assert.notEqual(first.promotion.dismissalKey, second.promotion.dismissalKey)
  disposePinia(first.pinia)
  disposePinia(second.pinia)
})

void test('rejects impossible calendar dates instead of normalizing campaign dates', (t) => {
  t.mock.timers.enable({
    apis: ['Date', 'setInterval'],
    now: new Date('2027-01-01T00:00:00Z'),
  })
  for (const date of [
    '2027-11-31T00:00:00Z',
    '2027-02-29T00:00:00Z',
    '2028-02-30T00:00:00+02:00',
  ]) {
    for (const field of ['startDate', 'endDate']) {
      assert.throws(
        () =>
          setup({
            ...campaign,
            startDate: '2027-01-01T00:00:00Z',
            endDate: '2029-01-01T00:00:00Z',
            [field]: date,
          }),
        /Invalid blackFriday config/,
      )
    }
  }
})

void test('accepts leap days and explicit offsets without changing the configured instant', (t) => {
  t.mock.timers.enable({
    apis: ['Date', 'setInterval'],
    now: new Date('2028-02-28T22:00:00Z'),
  })
  const { pinia, promotion } = setup({
    ...campaign,
    startDate: '2028-02-29T00:00:00+02:00',
    endDate: '2028-03-01T00:00:00+02:00',
  })
  t.after(() => disposePinia(pinia))
  assert.equal(promotion.active, true)
  assert.equal(promotion.countdown, '1 Day 00:00:00')
  assert.equal(promotion.end, Date.parse('2028-02-29T22:00:00Z'))
})
