import assert from 'node:assert/strict'
import { test } from 'node:test'

import { formatWhatsappText, isUrlNotificationToken } from './whatsapp-format'

await test('isUrlNotificationToken', async (t) => {
  await t.test('returns true for an https:// token', () => {
    assert.equal(isUrlNotificationToken('https://example.com/notify'), true)
  })

  await t.test('returns false for an FCM token', () => {
    assert.equal(isUrlNotificationToken('some-fcm-token'), false)
  })

  await t.test('returns false for http:// (non-https) tokens', () => {
    assert.equal(isUrlNotificationToken('http://example.com/notify'), false)
  })

  await t.test('returns false for null/undefined/empty tokens', () => {
    assert.equal(isUrlNotificationToken(undefined), false)
    assert.equal(isUrlNotificationToken(null), false)
    assert.equal(isUrlNotificationToken(''), false)
  })

  await t.test('trims whitespace and is case-insensitive', () => {
    assert.equal(isUrlNotificationToken('  HTTPS://example.com  '), true)
  })
})

await test('formatWhatsappText - boundaries', async (t) => {
  await t.test('bolds text surrounded by whitespace', () => {
    assert.deepEqual(formatWhatsappText('*boldme* test'), [
      { type: 'strong', children: ['boldme'] },
      ' test',
    ])
  })

  await t.test('does not bold a marker with no boundary at the end', () => {
    assert.deepEqual(
      formatWhatsappText('*donotboldme*no space or end of string'),
      ['*donotboldme*no space or end of string'],
    )
  })

  await t.test('bolds text bounded by punctuation', () => {
    assert.deepEqual(formatWhatsappText('your *IUC/Smartcard number*.'), [
      'your ',
      { type: 'strong', children: ['IUC/Smartcard number'] },
      '.',
    ])
  })

  await t.test('does not format a marker embedded mid-word', () => {
    assert.deepEqual(formatWhatsappText('(parenthesis*bold*test)'), [
      '(parenthesis*bold*test)',
    ])
  })

  await t.test('formats italic and strikethrough', () => {
    assert.deepEqual(formatWhatsappText('_it_ and ~s~'), [
      { type: 'em', children: ['it'] },
      ' and ',
      { type: 's', children: ['s'] },
    ])
  })

  await t.test(
    'formats a single character but not empty or padded spans',
    () => {
      assert.deepEqual(formatWhatsappText('*x* _ pad_ ~pad ~ ``'), [
        { type: 'strong', children: ['x'] },
        ' _ pad_ ~pad ~ ``',
      ])
    },
  )
})

await test('formatWhatsappText - quotes', async (t) => {
  await t.test('recognizes "> " prefixed lines as quotes', () => {
    assert.deepEqual(formatWhatsappText('> quoted text\nnext'), [
      { type: 'quote', children: ['quoted text'] },
      '\nnext',
    ])
  })

  await t.test('leaves a bare ">" with no following space untouched', () => {
    assert.deepEqual(formatWhatsappText('>threshold'), ['>threshold'])
  })
})

await test('formatWhatsappText - code', async (t) => {
  await t.test('wraps inline code', () => {
    assert.deepEqual(formatWhatsappText('`code`'), [
      { type: 'code', text: 'code' },
    ])
  })

  await t.test('wraps multiline triple-backtick code blocks', () => {
    assert.deepEqual(formatWhatsappText('```\nline one\nline two\n```'), [
      { type: 'code', text: '\nline one\nline two\n' },
    ])
  })

  await t.test('does not reformat markdown characters inside code', () => {
    assert.deepEqual(formatWhatsappText('`a *b* https://example.com`'), [
      { type: 'code', text: 'a *b* https://example.com' },
    ])
  })
})

function link(text: string, href = text) {
  return { type: 'link', text, href }
}

await test('formatWhatsappText - links', async (t) => {
  await t.test('linkifies a raw URL', () => {
    assert.deepEqual(formatWhatsappText('visit https://example.com today'), [
      'visit ',
      link('https://example.com'),
      ' today',
    ])
  })

  await t.test('strips unbalanced trailing punctuation from a URL', () => {
    assert.deepEqual(
      formatWhatsappText('Check this out (https://example.com).'),
      ['Check this out (', link('https://example.com'), ').'],
    )
  })

  await t.test(
    'keeps a balanced trailing parenthesis as part of the URL',
    () => {
      assert.deepEqual(
        formatWhatsappText('See https://example.com/page_(v2) for details.'),
        ['See ', link('https://example.com/page_(v2)'), ' for details.'],
      )
    },
  )

  await t.test(
    'preserves a legitimate trailing marker character that is part of the URL',
    () => {
      assert.deepEqual(
        formatWhatsappText('Download https://example.com/file_name_ now'),
        ['Download ', link('https://example.com/file_name_'), ' now'],
      )
    },
  )

  await t.test('bolds a URL wrapped in asterisks', () => {
    assert.deepEqual(formatWhatsappText('*https://example.com*'), [
      { type: 'strong', children: [link('https://example.com')] },
    ])
  })

  await t.test(
    'ignores delimiters inside URLs and code when formatting surrounding text',
    () => {
      assert.deepEqual(
        formatWhatsappText('_https://example.com/my_file_ *a `b*c` z*'),
        [
          { type: 'em', children: [link('https://example.com/my_file')] },
          ' ',
          {
            type: 'strong',
            children: ['a ', { type: 'code', text: 'b*c' }, ' z'],
          },
        ],
      )
    },
  )
})

await test('linkifies www with HTTPS and leaves non-web schemes as text', () => {
  assert.deepEqual(formatWhatsappText('mailto:a@example.com www.example.com'), [
    'mailto:a@example.com ',
    link('www.example.com', 'https://www.example.com'),
  ])
})

await test('literal object markers do not replace links or code in the message', () => {
  assert.deepEqual(formatWhatsappText('*\uFFFC* www.example.com `\uFFFC`'), [
    { type: 'strong', children: ['\uFFFC'] },
    ' ',
    link('www.example.com', 'https://www.example.com'),
    ' ',
    { type: 'code', text: '\uFFFC' },
  ])
})
