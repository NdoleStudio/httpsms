interface Turnstile {
  ready(callback: () => void): void
  render(
    container: string | HTMLElement,
    params: {
      sitekey: string
      action: string
      callback: (token: string) => void
      'error-callback': (error: string) => void
    },
  ): string | undefined
  remove(widgetId: string): void
}

let pending: Promise<Turnstile> | undefined

export function loadTurnstile(): Promise<Turnstile> {
  const browser = window as Window & { turnstile?: Turnstile }
  if (browser.turnstile) return Promise.resolve(browser.turnstile)
  if (pending) return pending

  pending = new Promise<Turnstile>((resolve, reject) => {
    const script = document.createElement('script')
    script.src =
      'https://challenges.cloudflare.com/turnstile/v0/api.js?render=explicit'
    const fail = () => {
      pending = undefined
      script.remove()
      reject(new Error('Could not load Turnstile'))
    }
    script.onerror = fail
    script.onload = () => {
      if (browser.turnstile) resolve(browser.turnstile)
      else fail()
    }
    document.head.appendChild(script)
  })
  return pending
}
