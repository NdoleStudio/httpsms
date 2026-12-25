import assert from 'node:assert/strict'
import { test } from 'node:test'
import { createPinia, setActivePinia } from 'pinia'
import { computed, ref } from 'vue'
import type { EntitiesPhone } from '../../shared/types/api'
import { usePhonesStore } from './phones'

function setupStore(activePhoneId?: string, count = 2) {
  const calls: { path: string; params?: Record<string, unknown> }[] = []
  const phones = [
    { id: 'first', phone_number: '+18005550199' },
    ...Array.from({ length: count - 2 }, (_, index) => ({
      id: `phone-${index}`,
      phone_number: `+1800555${String(index).padStart(4, '0')}`,
    })),
    { id: 'active', phone_number: '+18005550100' },
  ] as EntitiesPhone[]
  Object.assign(globalThis, {
    ref,
    computed,
    useApi: () => ({
      apiFetch: async (
        path: string,
        options: { params?: Record<string, unknown> },
      ) => {
        calls.push({ path, params: options.params })
        return { data: phones.slice(0, Number(options.params?.limit)) }
      },
    }),
    useAuthStore: () => ({ user: { active_phone_id: activePhoneId } }),
    useNotificationsStore: () => ({ addNotification: () => {} }),
  })
  setActivePinia(createPinia())
  return { store: usePhonesStore(), phones, calls }
}

void test('loading phones requests 100 and selects an active phone beyond the first 20', async () => {
  const { store, phones, calls } = setupStore('active', 100)

  await store.loadPhones()

  assert.deepEqual(calls, [{ path: '/v1/phones', params: { limit: 100 } }])
  assert.deepEqual(store.phones, phones)
  assert.equal(store.owner, '+18005550100')
})

test('cached phones skip a reload unless forced', async () => {
  const { store, calls } = setupStore()
  await store.loadPhones()

  await store.loadPhones()
  assert.equal(calls.length, 1)
  assert.equal(store.owner, '+18005550199')

  await store.loadPhones(true)
  assert.deepEqual(calls[1], {
    path: '/v1/phones',
    params: { limit: 100 },
  })
})
