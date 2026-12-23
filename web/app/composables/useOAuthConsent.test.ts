import assert from 'node:assert/strict'
import { test } from 'node:test'
import { ref } from 'vue'
import { useOAuthConsent } from './useOAuthConsent'

async function setup(loadUser: () => Promise<void>) {
  const firebaseAuth = {
    currentUser: { uid: 'owner', getIdToken: async () => 'fixture-token' },
  }
  const store = {
    authUser: { id: 'owner' },
    user: null as { id: string } | null,
    async loadUser() {
      await loadUser()
      store.user = { id: 'owner' }
    },
  }
  const submissions: URLSearchParams[] = []
  const callback = 'https://client.example.test/callback'
  let mounted!: () => Promise<void>
  Object.assign(globalThis, {
    ref,
    useRoute: () => ({ hash: '#' + 'x'.repeat(43) }),
    useRuntimeConfig: () => ({
      public: { mcpBaseUrl: 'https://mcp.example.test' },
    }),
    useNuxtApp: () => ({ $firebaseAuth: firebaseAuth }),
    useAuthStore: () => store,
    onMounted: (fn: typeof mounted) => {
      mounted = fn
    },
    onBeforeUnmount: () => {},
    location: { protocol: 'https:' },
    window: { location: { replace: () => {} } },
    fetch: async (url: URL, options: { body: URLSearchParams }) => {
      if (url.pathname === '/oauth/consent') {
        return Response.json({
          redirect_uri: callback,
          scopes: [{ value: 'phones:read' }],
        })
      }
      submissions.push(options.body)
      return Response.json({ redirect_uri: callback + '?code=fixture' })
    },
  })
  const consent = useOAuthConsent()
  await mounted()
  return { consent, firebaseAuth, submissions }
}

test('approval waits for the API account before submitting the Firebase token', async () => {
  let finish!: () => void
  const pending = new Promise<void>((resolve) => {
    finish = resolve
  })
  const { consent, submissions } = await setup(() => pending)
  const decision = consent.decide('allow')
  await new Promise((resolve) => setImmediate(resolve))
  assert.equal(submissions.length, 0)
  finish()
  await decision
  assert.equal(submissions.length, 1)
  assert.equal(submissions[0]?.get('id_token'), 'fixture-token')
  assert.deepEqual(submissions[0]?.getAll('approved_scopes'), ['phones:read'])
})

test('a failed account lookup blocks approval but not token-free denial', async () => {
  let calls = 0
  const { consent, submissions } = await setup(async () => {
    calls++
    throw new Error('offline')
  })
  await consent.decide('allow')
  assert.ok(consent.error.value)
  assert.equal(submissions.length, 0)
  await consent.decide('deny')
  assert.equal(calls, 1)
  assert.equal(submissions[0]?.get('denied'), '1')
  assert.equal(submissions[0]?.has('id_token'), false)
})

test('changing Firebase accounts during provisioning cancels approval', async () => {
  const { consent, firebaseAuth, submissions } = await setup(async () => {
    firebaseAuth.currentUser = {
      uid: 'other',
      getIdToken: async () => 'other-token',
    }
  })
  await consent.decide('allow')
  assert.match(consent.error.value, /account changed/)
  assert.equal(submissions.length, 0)
})
