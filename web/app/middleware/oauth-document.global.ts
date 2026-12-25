// Switching SPA routes cannot unload analytics or install the consent document's CSP.
const consentPath = '/oauth/consent'
const startedOnConsent =
  !import.meta.server &&
  [consentPath, `${consentPath}/`].includes(location.pathname)

export default defineNuxtRouteMiddleware((to) => {
  if (import.meta.server) return
  const path = to.path.toLowerCase().replace(/\/$/, '')
  if (
    path !== consentPath &&
    !(path === '/login' && to.query.to === consentPath)
  )
    return

  if (startedOnConsent) {
    if (
      import.meta.dev ||
      document.querySelector(
        'meta[http-equiv="Content-Security-Policy"][content^="script-src "]',
      )
    )
      return
    throw createError({
      statusCode: 503,
      message: 'Could not load the protected consent page.',
    })
  }
  return navigateTo(consentPath + to.hash, { external: true, replace: true })
})
