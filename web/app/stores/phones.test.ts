import assert from 'node:assert/strict'
import { test } from 'node:test'
import { createPinia, setActivePinia } from 'pinia'
import { computed, ref } from 'vue'
import type { EntitiesPhone } from '../../shared/types/api'
import { usePhonesStore } from './phones'

function setupStore(activePhoneId?: string) {
  const calls: { path: string; params?: Record<string, unknown> }[] = []
  const phones = [
    { id: 'first', phone_number: '+18005550199' },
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
        return { data: phones }
      },
    }),
    useAuthStore: () => ({ user: { active_phone_id: activePhoneId } }),
    useNotificationsStore: () => ({ addNotification: () => {} }),
  })
  setActivePinia(createPinia())
  return { store: usePhonesStore(), phones, calls }
}

test('loading phones requests 20 and selects the active phone', async () => {
  const { store, phones, calls } = setupStore('active')

  await store.loadPhones()

  assert.deepEqual(calls, [{ path: '/v1/phones', params: { limit: 20 } }])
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
    params: { limit: 20 },
  })
})
