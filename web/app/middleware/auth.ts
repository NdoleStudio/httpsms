import { useAuthStore } from '../stores/auth'

export default defineNuxtRouteMiddleware(async (to) => {
  const authStore = useAuthStore()

  if (!authStore.authStateChanged) {
    await new Promise<void>((resolve) => {
      const stop = watch(
        () => authStore.authStateChanged,
        (changed) => {
          if (changed) {
            stop()
            resolve()
          }
        },
        { immediate: true },
      )
    })
  }

  if (authStore.authUser === null) {
    const consent =
      to.path === '/oauth/consent' || to.path === '/oauth/consent/'
    return navigateTo({
      path: '/login',
      query: { to: consent ? '/oauth/consent' : to.path },
      hash: consent ? to.hash : '',
    })
  }
})
