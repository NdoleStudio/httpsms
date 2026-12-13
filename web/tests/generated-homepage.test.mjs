import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import { test } from 'node:test'

test('the generated homepage has no content after the document', async () => {
  const html = (await readFile('.output/public/index.html', 'utf8')).trimEnd()
  const end = '</html>'
  assert.ok(html.endsWith(end), 'Homepage is missing its closing tag')
  assert.equal(html.indexOf(end), html.length - end.length)
})
