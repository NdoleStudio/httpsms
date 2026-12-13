/**
 * Returns true when the given phone notification token is a URL (HTTP notification
 * transport) instead of an FCM token.
 */
export function isUrlNotificationToken(
  fcmToken?: string | null | undefined,
): boolean {
  if (!fcmToken) {
    return false
  }
  return fcmToken.trim().toLowerCase().startsWith('https://')
}

export type WhatsappToken =
  | string
  | { type: 'code'; text: string }
  | { type: 'link'; text: string; href: string }
  | { type: 'strong' | 'em' | 's' | 'quote'; children: WhatsappToken[] }

// Character class (as a regex source string) that is treated as a valid
// boundary around a formatting marker: whitespace, common punctuation, or
// the start/end of the string.
// Other formatting markers also count so that `_*text*_` can nest.
const BOUNDARY_CHARS = String.raw`\s.,!?;:'"()\[\]{}<>*_~-`

function withBoundaries(pattern: string): string {
  return `(?<=^|[${BOUNDARY_CHARS}])${pattern}(?=$|[${BOUNDARY_CHARS}])`
}

const OBJECT = '\uFFFC'
const LITERALS = new RegExp(
  [
    withBoundaries('```[^`]+```'),
    withBoundaries('`\\S(?:[^`\\n]*\\S)?`'),
    String.raw`(?:https?://|www\.)[^\s<>]+`,
    OBJECT,
  ].join('|'),
  'gi',
)
const INLINE = [
  withBoundaries('\\*\\S(?:[^*\\n]*\\S)?\\*'),
  withBoundaries('_\\S(?:[^_\\n]*\\S)?_'),
  withBoundaries('~\\S(?:[^~\\n]*\\S)?~'),
  OBJECT,
].join('|')
const INLINE_PATTERN = new RegExp(INLINE, 'gm')
const MESSAGE_PATTERN = new RegExp(`^> .*|${INLINE}`, 'gm')

// Sentence punctuation that is always treated as trailing text, never part
// of a URL (balanced closing parentheses are handled separately below).
const URL_TRAILING_PUNCTUATION = new Set([
  ',',
  '.',
  ';',
  ':',
  '!',
  '?',
  "'",
  '"',
  ']',
  '}',
])

// WhatsApp formatting-marker characters. A trailing one of these is only
// stripped from a URL when it pairs with a matching opening delimiter
// immediately before the URL (e.g. the closing `*` in `*https://x.com*`),
// so legitimate URL characters like the trailing `_` in `.../file_name_`
// are preserved.
const URL_TRAILING_MARKERS = new Set(['*', '_', '~', '`'])

/**
 * Splits a raw URL match into the actual URL and any trailing characters
 * that aren't part of it. Closing parentheses are balance-checked so URLs
 * such as `https://example.com/page_(v2)` keep their closing parenthesis.
 */
function splitTrailingPunctuation(
  raw: string,
  text: string,
  offset: number,
): {
  url: string
  trailing: string
} {
  let end = raw.length
  while (end > 0) {
    const char = raw[end - 1] as string
    if (char === ')') {
      const opens = (raw.slice(0, end).match(/\(/g) ?? []).length
      const closes = (raw.slice(0, end).match(/\)/g) ?? []).length
      if (closes <= opens) break
      end--
      continue
    }
    if (!URL_TRAILING_PUNCTUATION.has(char)) break
    end--
  }

  let start = offset
  while (URL_TRAILING_MARKERS.has(text.charAt(start - 1))) start--
  for (let i = start; i < offset; i++) {
    if (text[i] === raw[end - 1]) end--
  }

  return { url: raw.slice(0, end), trailing: raw.slice(end) }
}

function tokenize(
  text: string,
  pattern: RegExp,
  literals: ArrayIterator<WhatsappToken>,
): WhatsappToken[] {
  const tokens: WhatsappToken[] = []
  let cursor = 0
  for (const match of text.matchAll(pattern)) {
    if (match.index > cursor) tokens.push(text.slice(cursor, match.index))
    const raw = match[0]
    cursor = match.index + raw.length
    if (raw === OBJECT) {
      tokens.push(literals.next().value!)
    } else if (raw.startsWith('>')) {
      tokens.push({
        type: 'quote',
        children: tokenize(raw.slice(2), INLINE_PATTERN, literals),
      })
    } else {
      const type = raw.startsWith('*')
        ? 'strong'
        : raw.startsWith('_')
          ? 'em'
          : 's'
      tokens.push({
        type,
        children: tokenize(raw.slice(1, -1), INLINE_PATTERN, literals),
      })
    }
  }
  if (cursor < text.length) tokens.push(text.slice(cursor))
  return tokens
}

export function formatWhatsappText(text: string): WhatsappToken[] {
  // Keep URLs and code opaque while pairing formatting markers. Each OBJECT
  // (including one in the original message) consumes one literal in order.
  const literals: WhatsappToken[] = []
  const masked = text.replace(LITERALS, (raw, offset: number) => {
    if (raw === OBJECT) {
      literals.push(raw)
    } else if (raw.startsWith('`')) {
      const n = raw.startsWith('```') ? 3 : 1
      literals.push({ type: 'code', text: raw.slice(n, -n) })
    } else {
      const { url, trailing } = splitTrailingPunctuation(raw, text, offset)
      literals.push({
        type: 'link',
        text: url,
        href: /^www\./i.test(url) ? `https://${url}` : url,
      })
      return OBJECT + trailing
    }
    return OBJECT
  })
  return tokenize(masked, MESSAGE_PATTERN, literals.values())
}
