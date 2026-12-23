/// <reference types="cloudflare-turnstile" />

let pending: Promise<Turnstile.Turnstile> | undefined

export function loadTurnstile(): Promise<Turnstile.Turnstile> {
  const browser = window as Window & { turnstile?: Turnstile.Turnstile }
  if (browser.turnstile) return Promise.resolve(browser.turnstile)
  if (pending) return pending

  pending = new Promise<Turnstile.Turnstile>((resolve, reject) => {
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
