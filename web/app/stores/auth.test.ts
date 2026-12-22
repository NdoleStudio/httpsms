import assert from 'node:assert/strict'
import { test } from 'node:test'
import { createPinia, setActivePinia } from 'pinia'
import { ref } from 'vue'
import type { User as FirebaseUser } from 'firebase/auth'
import { useApi, setAuthHeader, setApiKey } from '../composables/useApi'
import { useAuthStore } from './auth'

interface UserResponse {
  data: {
    id: string
    api_key: string
    subscription_name?: string
    timezone?: string
  }
}

function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>((done) => {
    resolve = done
  })
  return { promise, resolve }
}

function firebaseUser(id: string, token = Promise.resolve(`token-${id}`)) {
  return {
    uid: id,
    email: null,
    displayName: null,
    getIdToken: () => token,
  } as FirebaseUser
}

function setupStore() {
  const calls: Headers[] = []
  const signals: (AbortSignal | undefined)[] = []
  let response = Promise.resolve<UserResponse>({
    data: { id: 'account-a', api_key: 'key-a' },
  })
  Object.assign(globalThis, {
    ref,
    useApi,
    useRuntimeConfig: () => ({
      public: { apiBaseUrl: 'https://api.example.test' },
    }),
    $fetch: {
      create:
        (config: {
          headers: HeadersInit
          onRequest: (context: { options: { headers: Headers } }) => void
        }) =>
        async (_url: string, request?: { signal?: AbortSignal }) => {
          signals.push(request?.signal)
          const options = { headers: new Headers(config.headers) }
          config.onRequest({ options })
          calls.push(options.headers)
          return response
        },
    },
    usePhonesStore: () => ({
      activePhone: { id: 'phone-a' },
      loadPhones: async () => {},
    }),
  })
  setAuthHeader(null)
  setApiKey(null)
  setActivePinia(createPinia())
  const store = useAuthStore()
  return {
    store,
    calls,
    signals,
    respondWith: (next: Promise<UserResponse>) => {
      response = next
    },
  }
}

test('concurrent key rotations share one request until it finishes', async () => {
  const { store, respondWith, calls } = setupStore()
  const pending = deferred<UserResponse>()
  respondWith(pending.promise)
  const first = store.rotateApiKey('account-a')
  const second = store.rotateApiKey('account-a')
  pending.resolve({ data: { id: 'account-a', api_key: 'rotated' } })
  await Promise.all([first, second])
  assert.equal(calls.length, 1)
  await store.rotateApiKey('account-a')
  assert.equal(calls.length, 2)
  assert.equal(calls.at(-1)?.get('x-api-key'), 'rotated')
})

for (const outcome of ['aborted', 'failed']) {
  void test(`a newer ${outcome} load does not invalidate a successful initial account load`, async () => {
    const { store, respondWith, calls } = setupStore()
    const first = deferred<UserResponse>()
    respondWith(first.promise)
    const initial = store.loadUser()
    if (outcome === 'aborted') {
      respondWith(
        Promise.resolve({ data: { id: 'account-a', api_key: 'aborted' } }),
      )
      await store.loadUser(AbortSignal.abort())
    } else {
      respondWith(Promise.reject(new Error('offline')))
      await assert.rejects(() => store.loadUser(), /offline/)
    }
    first.resolve({ data: { id: 'account-a', api_key: 'first' } })
    await initial
    respondWith(first.promise)
    await useApi().apiFetch('/v1/messages')
    assert.equal(store.user?.api_key, 'first')
    assert.equal(calls.at(-1)?.get('x-api-key'), 'first')
  })
}

for (const operation of ['update', 'rotate']) {
  void test(`an uncontested ${operation} accepts the current account snapshot`, async () => {
    const { store, respondWith, calls } = setupStore()
    await store.loadUser()
    respondWith(
      Promise.resolve({
        data: {
          id: 'account-a',
          api_key: 'current-key',
          timezone: 'UTC',
          subscription_name: '10k-monthly',
        },
      }),
    )
    if (operation === 'rotate') await store.rotateApiKey('account-a')
    else await store.updateUser({ timezone: 'UTC' })

    await useApi().apiFetch('/v1/messages')
    assert.equal(calls.at(-1)?.get('x-api-key'), 'current-key')
    assert.equal(store.user?.subscription_name, '10k-monthly')
    assert.equal(store.user?.timezone, 'UTC')
  })

  void test(`${operation} started during billing refresh keeps the paid tier`, async () => {
    const { store, respondWith } = setupStore()
    await store.loadUser()
    const fresh = deferred<UserResponse>()
    respondWith(fresh.promise)
    const load = store.loadUser()
    const mutation = deferred<UserResponse>()
    respondWith(mutation.promise)
    const save =
      operation === 'rotate'
        ? store.rotateApiKey('account-a')
        : store.updateUser({ timezone: 'UTC' })
    fresh.resolve({
      data: {
        id: 'account-a',
        api_key: 'old',
        subscription_name: '5k-monthly',
      },
    })
    await load
    mutation.resolve({
      data: { id: 'account-a', api_key: 'new', subscription_name: 'free' },
    })
    await save
    assert.equal(store.user?.subscription_name, '5k-monthly')
  })

  for (const order of ['load first', 'mutation first']) {
    void test(`overlapping ${operation} and billing refresh preserve both results: ${order}`, async () => {
      const { store, respondWith, calls } = setupStore()
      await store.loadUser()
      const mutation = deferred<UserResponse>()
      respondWith(mutation.promise)
      const save =
        operation === 'rotate'
          ? store.rotateApiKey('account-a')
          : store.updateUser({ timezone: 'UTC' })
      const fresh = deferred<UserResponse>()
      respondWith(fresh.promise)
      const load = store.loadUser()
      const updated = {
        data: {
          id: 'account-a',
          api_key: 'rotated',
          timezone: 'UTC',
          subscription_name: 'free',
        },
      }
      const paid = {
        data: {
          id: 'account-a',
          api_key: 'original',
          timezone: 'Europe/Paris',
          subscription_name: 'pro-monthly',
        },
      }
      if (order === 'load first') {
        fresh.resolve(paid)
        await load
        mutation.resolve(updated)
      } else {
        mutation.resolve(updated)
        await save
        fresh.resolve(paid)
      }
      await Promise.all([save, load])
      await useApi().apiFetch('/v1/messages')
      assert.equal(store.user?.subscription_name, 'pro-monthly')
      assert.equal(
        store.user?.timezone,
        operation === 'update' ? 'UTC' : 'Europe/Paris',
      )
      assert.equal(
        calls.at(-1)?.get('x-api-key'),
        operation === 'rotate' ? 'rotated' : 'original',
      )
    })
  }
}

void test('an earlier page load without a signal cannot overwrite a newer billing refresh', async () => {
  const { store, calls, respondWith } = setupStore()
  const stale = deferred<UserResponse>()
  respondWith(stale.promise)
  const load = store.loadUser()
  respondWith(Promise.resolve({ data: { id: 'account-a', api_key: 'new' } }))
  await store.loadUser(new AbortController().signal)
  stale.resolve({ data: { id: 'account-a', api_key: 'stale' } })
  await load
  await useApi().apiFetch('/v1/messages')
  assert.equal(store.user?.api_key, 'new')
  assert.equal(calls.at(-1)?.get('x-api-key'), 'new')
})

void test('an aborted account refresh cannot overwrite a newer user or API key', async () => {
  const { store, calls, signals, respondWith } = setupStore()
  const stale = deferred<UserResponse>()
  const request = new AbortController()
  respondWith(stale.promise)
  const load = store.loadUser(request.signal)
  request.abort()
  respondWith(Promise.resolve({ data: { id: 'account-a', api_key: 'new' } }))
  await store.loadUser()
  stale.resolve({ data: { id: 'account-a', api_key: 'old' } })
  await load
  await useApi().apiFetch('/v1/messages')

  assert.equal(store.user?.api_key, 'new')
  assert.equal(calls.at(-1)?.get('x-api-key'), 'new')
  assert.equal(signals[0], request.signal)
})

test('loading a user sends its API key alongside bearer auth on shared requests', async () => {
  const { store, calls, respondWith } = setupStore()
  const client = useApi().apiFetch
  await store.onAuthStateChanged(firebaseUser('account-a'))
  await store.loadUser()
  await client('/v1/messages')

  assert.equal(calls.at(-1)?.get('Authorization'), 'Bearer token-account-a')
  assert.equal(calls.at(-1)?.get('x-api-key'), 'key-a')

  respondWith(
    Promise.resolve({ data: { id: 'account-a', api_key: 'new-key-a' } }),
  )
  await store.loadUser()
  await client('/v1/messages')
  assert.equal(calls.at(-1)?.get('x-api-key'), 'new-key-a')
})

for (const logout of ['reset', 'auth callback', 'token callback'] as const) {
  test(`a pending user load cannot restore credentials after ${logout}`, async () => {
    const { store, calls, respondWith } = setupStore()
    await store.onAuthStateChanged(firebaseUser('account-a'))
    await store.loadUser()
    const pending = deferred<UserResponse>()
    respondWith(pending.promise)
    const load = store.loadUser()

    if (logout === 'reset') store.resetState()
    if (logout === 'auth callback') await store.onAuthStateChanged(null)
    if (logout === 'token callback') await store.onIdTokenChanged(null)
    pending.resolve({ data: { id: 'account-a', api_key: 'old-key-a' } })
    await load
    await useApi().apiFetch('/v1/messages')

    assert.equal(store.user, null)
    assert.equal(store.authUser, null)
    assert.equal(calls.at(-1)?.has('Authorization'), false)
    assert.equal(calls.at(-1)?.has('x-api-key'), false)
  })
}

for (const switchAccount of ['firebase', 'action'] as const) {
  test(`switching accounts through ${switchAccount} clears old keys and discards pending loads`, async () => {
    const { store, calls, respondWith } = setupStore()
    await store.onAuthStateChanged(firebaseUser('account-a'))
    await store.loadUser()
    const pending = deferred<UserResponse>()
    respondWith(pending.promise)
    const oldLoad = store.loadUser()
    respondWith(
      Promise.resolve({ data: { id: 'account-b', api_key: 'key-b' } }),
    )

    if (switchAccount === 'firebase') {
      await store.onAuthStateChanged(firebaseUser('account-b'))
      await store.loadUser()
    } else {
      await store.setAuthUserAction({
        id: 'account-b',
        email: null,
        displayName: null,
      })
    }
    assert.equal(calls.at(-1)?.has('x-api-key'), false)
    pending.resolve({ data: { id: 'account-a', api_key: 'old-key-a' } })
    await oldLoad
    await useApi().apiFetch('/v1/messages')

    assert.equal(store.user?.id, 'account-b')
    assert.equal(calls.at(-1)?.get('x-api-key'), 'key-b')
  })
}

test('logging back into the same account does not revive an earlier session response', async () => {
  const { store, calls, respondWith } = setupStore()
  await store.onAuthStateChanged(firebaseUser('account-a'))
  const pending = deferred<UserResponse>()
  respondWith(pending.promise)
  const oldLoad = store.loadUser()
  store.resetState()
  await store.onAuthStateChanged(firebaseUser('account-a'))
  respondWith(
    Promise.resolve({ data: { id: 'account-a', api_key: 'new-key-a' } }),
  )
  await store.loadUser()
  pending.resolve({ data: { id: 'account-a', api_key: 'old-key-a' } })
  await oldLoad
  await useApi().apiFetch('/v1/messages')

  assert.equal(calls.at(-1)?.get('x-api-key'), 'new-key-a')
})

for (const operation of ['update', 'rotate'] as const) {
  test(`a pending ${operation} cannot restore credentials after logout`, async () => {
    const { store, calls, respondWith } = setupStore()
    await store.onAuthStateChanged(firebaseUser('account-a'))
    const pending = deferred<UserResponse>()
    respondWith(pending.promise)
    const request =
      operation === 'update'
        ? store.updateUser({ timezone: 'UTC' })
        : store.rotateApiKey('account-a')
    store.resetState()
    pending.resolve({ data: { id: 'account-a', api_key: 'old-key-a' } })
    await request
    await useApi().apiFetch('/v1/messages')

    assert.equal(store.user, null)
    assert.equal(calls.at(-1)?.has('x-api-key'), false)
  })
}

test('a pending Firebase token cannot restore credentials after logout', async () => {
  const { store, calls } = setupStore()
  const token = deferred<string>()
  const login = store.onAuthStateChanged(
    firebaseUser('account-a', token.promise),
  )
  store.resetState()
  token.resolve('old-token-a')
  await login
  await useApi().apiFetch('/v1/messages')

  assert.equal(store.authUser, null)
  assert.equal(calls.at(-1)?.has('Authorization'), false)
})
