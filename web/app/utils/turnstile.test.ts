import assert from 'node:assert/strict'
import { test } from 'node:test'
import { loadTurnstile } from './turnstile'

void test('search waits for Turnstile and can retry a failed script load', async () => {
  const scripts: HTMLScriptElement[] = []
  const browser = { turnstile: undefined as object | undefined }
  Object.assign(globalThis, {
    window: browser,
    document: {
      createElement: () => ({ remove: () => undefined }),
      head: {
        appendChild: (script: HTMLScriptElement) => scripts.push(script),
      },
    },
  })
  const first = loadTurnstile()
  scripts[0]?.onerror?.('offline')
  await assert.rejects(first, /Turnstile/)

  const retry = loadTurnstile()
  const concurrent = loadTurnstile()
  assert.equal(scripts.length, 2)
  browser.turnstile = { ready: () => undefined }
  const script = scripts[1]
  assert.ok(script)
  script.onload?.(new Event('load'))
  assert.equal(await retry, browser.turnstile)
  assert.equal(await concurrent, browser.turnstile)
  assert.equal(await loadTurnstile(), browser.turnstile)
  assert.equal(scripts.length, 2)
})
