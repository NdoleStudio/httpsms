import assert from 'node:assert/strict'
import { test } from 'node:test'
import { h } from 'vue'
import { renderToString } from 'vue/server-renderer'
import WhatsappText from '../components/WhatsappText'

test('message markup remains text inside formatting and link attributes are escaped', async () => {
  const html = await renderToString(
    h(WhatsappText, { text: '*<b>Hello</b>* https://example.com/?a=1&b=2' }),
  )
  assert.equal(
    html,
    '<span><strong>&lt;b&gt;Hello&lt;/b&gt;</strong> <a href="https://example.com/?a=1&amp;b=2" target="_blank" rel="noopener noreferrer">https://example.com/?a=1&amp;b=2</a></span>',
  )
})

test('thread previews keep nested formatting without creating nested links', async () => {
  const html = await renderToString(
    h('a', { href: '/threads/1' }, [
      h(WhatsappText, { text: '_*www.example.com*_', links: false }),
    ]),
  )
  assert.equal(
    html,
    '<a href="/threads/1"><span><em><strong>www.example.com</strong></em></span></a>',
  )
})
