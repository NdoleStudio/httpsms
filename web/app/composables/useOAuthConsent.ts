interface Consent {
  client_name: string
  redirect_uri: string
  scopes: { value: string; description: string }[]
}

export function useOAuthConsent(enabled = true) {
  const authStore = useAuthStore()
  const account = authStore.authUser
  const { $firebaseAuth } = useNuxtApp()
  const transaction = useRoute().hash.slice(1)
  const baseUrl = useRuntimeConfig().public.mcpBaseUrl
  const details = ref<Consent>()
  const selected = ref<string[]>([])
  const pending = ref<'allow' | 'deny'>()
  const error = ref('')
  const expired =
    'This request is invalid or has expired. Start again from your MCP client.'
  const controller = new AbortController()
  onBeforeUnmount(() => {
    controller.abort()
  })

  async function post<T>(
    action: 'consent' | 'firebase/complete',
    body: URLSearchParams,
  ): Promise<T> {
    const server = new URL(baseUrl)
    const local =
      server.protocol === 'http:' &&
      location.protocol === 'http:' &&
      ['localhost', '127.0.0.1', '[::1]'].includes(server.hostname)
    if (
      (!local && server.protocol !== 'https:') ||
      server.username ||
      server.password
    ) {
      error.value =
        'The MCP server needs a trusted HTTPS address. Contact your administrator.'
      throw new Error('Invalid MCP origin')
    }
    const endpoint =
      action === 'consent'
        ? new URL('/oauth/consent', server.origin)
        : new URL('/oauth/firebase/complete', server.origin)
    body.set('transaction_id', transaction)
    const response = await fetch(endpoint, {
      method: 'POST',
      credentials: 'omit',
      redirect: 'error',
      referrerPolicy: 'no-referrer',
      signal: controller.signal,
      body,
    })
    if (!response.ok) {
      if (response.status === 400) {
        details.value = undefined
        error.value = expired
      } else if (response.status === 401) {
        error.value = 'Your session has expired. Sign in again to continue.'
      }
      throw new Error('Consent request failed')
    }
    return response.json()
  }

  onMounted(async () => {
    if (!enabled) return
    if (window.self !== window.top || !/^[\w-]{43}$/.test(transaction)) {
      error.value = expired
      return
    }
    try {
      details.value = await post<Consent>('consent', new URLSearchParams())
      selected.value = details.value.scopes.map((scope) => scope.value)
    } catch {
      error.value ||=
        'Could not load this request. Reload the page to try again.'
    }
  })

  async function decide(decision: 'allow' | 'deny') {
    if (!details.value || pending.value) return
    pending.value = decision
    error.value = ''
    try {
      const body = new URLSearchParams({ browser_completion: '1' })
      if (decision === 'deny') {
        body.set('denied', '1')
      } else {
        const user = $firebaseAuth.currentUser
        const accountChanged =
          'Your account changed. Reload the page to review access.'
        if (
          !user ||
          user.uid !== account?.id ||
          authStore.authUser?.id !== user.uid
        ) {
          error.value = accountChanged
          return
        }
        // The blank consent layout skips the dashboard's first-login provisioning.
        try {
          await authStore.loadUser(controller.signal)
        } catch {
          error.value = 'Could not load your httpSMS account. Please try again.'
          return
        }
        const token = await user.getIdToken()
        if (
          !token ||
          authStore.user?.id !== user.uid ||
          authStore.authUser?.id !== user.uid ||
          $firebaseAuth.currentUser !== user
        ) {
          error.value = accountChanged
          return
        }
        body.set('id_token', token)
        for (const scope of selected.value)
          body.append('approved_scopes', scope)
      }
      const result = await post<{ redirect_uri: string }>(
        'firebase/complete',
        body,
      )
      const target = new URL(result.redirect_uri)
      const callback = new URL(details.value.redirect_uri)
      if (
        target.origin !== callback.origin ||
        target.pathname !== callback.pathname ||
        !['https:', 'http:'].includes(target.protocol)
      ) {
        error.value =
          'The return address changed. Start again from your MCP client.'
        return
      }
      if (!controller.signal.aborted) window.location.replace(target.href)
    } catch {
      error.value ||= 'Could not complete this request. Please try again.'
    } finally {
      pending.value = undefined
    }
  }

  return { account, details, selected, pending, error, decide }
}
