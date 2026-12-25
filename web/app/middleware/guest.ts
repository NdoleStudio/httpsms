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

  if (authStore.authUser !== null) {
    if (to.query.to === '/oauth/consent' && to.hash) {
      return navigateTo({ path: '/oauth/consent', hash: to.hash })
    }
    return navigateTo('/threads')
  }
})
