import assert from 'node:assert/strict'
import { test } from 'node:test'
import { createPinia, setActivePinia } from 'pinia'
import { useAuthStore } from '../stores/auth'
import { ref } from 'vue'
import {
  createMemoryHistory,
  createRouter,
  type NavigationGuard,
} from 'vue-router'
import { useGoBack } from '../composables/useGoBack'

void test('OAuth entry leaves the ordinary SPA before showing consent or login', async () => {
  const hash = '#' + 'a'.repeat(43)
  const router = createRouter({
    history: createMemoryHistory(),
    routes: ['/login', '/oauth/consent', '/threads'].map((path) => ({
      path,
      component: {},
    })),
  })
  Object.assign(globalThis, {
    location: { pathname: '/threads' },
    defineNuxtRouteMiddleware: (guard: NavigationGuard) => guard,
    navigateTo: (path: string, options: { external: boolean }) => ({
      path,
      ...options,
    }),
  })
  const { default: guard } = await import('../middleware/oauth-document.global')
  const from = router.currentRoute.value
  for (const path of ['/oauth/consent', '/login?to=/oauth/consent']) {
    await router.push(path + hash)
    const to = router.currentRoute.value
    assert.deepEqual(await guard(to, from), {
      path: '/oauth/consent' + hash,
      external: true,
      replace: true,
    })
  }
  await router.push('/login')
  assert.equal(await guard(router.currentRoute.value, from), undefined)
})

void test('login preserves the consent fragment without sending it in the query', async () => {
  const hash = '#' + 'a'.repeat(43)
  Object.assign(globalThis, {
    defineNuxtRouteMiddleware: (guard: NavigationGuard) => guard,
    ref,
    useApi: () => ({}),
    navigateTo: (to: unknown) => to,
  })
  setActivePinia(createPinia())
  useAuthStore().authStateChanged = true
  const { default: auth } = await import('../middleware/auth')
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/oauth/consent', component: {} }],
  })
  const from = router.currentRoute.value
  await router.push({ path: '/oauth/consent', hash })
  const redirect = await auth(router.currentRoute.value, from)
  assert.deepEqual(redirect, {
    path: '/login',
    query: { to: '/oauth/consent' },
    hash,
  })
})

test('returning home from login bypasses the dashboard preference for that visit only', async () => {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: ['/login', '/threads', '/blog'].map((path) => ({
      path,
      name: path.slice(1),
      component: {},
    })),
  })
  Object.assign(globalThis, {
    defineNuxtRouteMiddleware: (guard: NavigationGuard) =>
      router.addRoute({
        path: '/',
        name: 'index',
        component: {},
        beforeEnter: guard,
      }),
    useRouter: () => router,
    localStorage: {
      getItem: (key: string) =>
        key === 'httpsms_redirect_to_threads' ? 'true' : null,
    },
    navigateTo: (path: string) => path,
  })
  await import('../middleware/redirectToThreads')

  await router.push({
    path: '/login',
    query: { to: '/threads/' },
    state: { position: 0 },
  })
  await useGoBack()()
  assert.equal(router.currentRoute.value.path, '/')
  router.options.history.go(-1, false)
  assert.equal(router.options.history.location, '/')

  await router.push('/blog')
  await router.push('/')
  assert.equal(router.currentRoute.value.path, '/threads')
})

test('Go Back returns to the preceding page when login has a positive history position', async () => {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: ['/login', '/blog'].map((path) => ({ path, component: {} })),
  })
  Object.assign(globalThis, { useRouter: () => router })
  await router.push('/blog')
  await router.push({ path: '/login', state: { position: 1 } })

  const navigated = new Promise<void>((resolve) =>
    router.afterEach(() => resolve()),
  )
  useGoBack()()
  await navigated
  assert.equal(router.currentRoute.value.path, '/blog')
})
