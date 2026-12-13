import { defineComponent, h, type VNode } from 'vue'
import {
  formatWhatsappText,
  type WhatsappToken,
} from '../utils/whatsapp-format'

function renderToken(token: WhatsappToken, links: boolean): string | VNode {
  if (typeof token === 'string') return token
  if (token.type === 'code') return h('code', token.text)
  if (token.type === 'link') {
    return links
      ? h(
          'a',
          { href: token.href, target: '_blank', rel: 'noopener noreferrer' },
          token.text,
        )
      : token.text
  }
  const children = token.children.map((child) => renderToken(child, links))
  if (token.type === 'quote') {
    return h(
      'span',
      {
        class: 'd-block pl-2',
        style: { borderLeft: '3px solid currentColor', opacity: 0.8 },
      },
      children,
    )
  }
  return h(token.type, children)
}

export default defineComponent({
  props: {
    text: { type: String, required: true },
    links: { type: Boolean, default: true },
  },
  setup(props) {
    return () =>
      h(
        'span',
        formatWhatsappText(props.text).map((token) =>
          renderToken(token, props.links),
        ),
      )
  },
})
