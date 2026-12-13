import assert from 'node:assert/strict'
import { test } from 'node:test'
import { h } from 'vue'
import { renderToString } from 'vue/server-renderer'
import WhatsappText from '../components/WhatsappText'

await test('message text and link attributes are escaped inside formatting', async () => {
  const rendered = await renderToString(
    h(WhatsappText, { text: '*2 < 3 & 4 > 1* https://example.com/?a=1&b=2' }),
  )
  assert.match(rendered, /<strong>2 &lt; 3 &amp; 4 &gt; 1<\/strong>/)
  assert.match(rendered, /href="https:\/\/example\.com\/\?a=1&amp;b=2"/)
})

await test('thread previews keep nested formatting without creating nested links', async () => {
  const rendered = await renderToString(
    h('a', { href: '/threads/1' }, [
      h(WhatsappText, { text: '_*www.example.com*_', links: false }),
    ]),
  )
  assert.equal([...rendered.matchAll(/<a\b/g)].length, 1)
  assert.match(rendered, /<em><strong>www\.example\.com<\/strong><\/em>/)
})
