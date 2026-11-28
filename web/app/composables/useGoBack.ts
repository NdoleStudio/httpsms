import type { RouteLocationRaw } from 'vue-router'

export function useGoBack() {
  const router = useRouter()

  return (route?: RouteLocationRaw) => {
    if (route) return router.push(route)

    const { position } = router.options.history.state
    if (typeof position === 'number' ? position > 0 : window.history.length > 1)
      return router.back()

    return router.replace({ name: 'index' })
  }
}
