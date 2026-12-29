<script setup lang="ts">
import { mdiCellphone, mdiPause, mdiPlay } from '@mdi/js'

const clients = [
  {
    name: 'Claude',
    x: 75,
    color: '#ef8967',
    route: 'M75 90 V102 Q75 118 91 118 H245',
  },
  { name: 'Codex', x: 245, color: '#66bdff', route: 'M245 90 V118' },
  {
    name: 'Antigravity',
    x: 415,
    color: '#88dca4',
    route: 'M415 90 V102 Q415 118 399 118 H245',
  },
]

const diagram = ref<SVGSVGElement>()
const paused = ref(false)

function toggleMotion() {
  paused.value = !paused.value
  if (paused.value) {
    diagram.value?.pauseAnimations()
  } else {
    diagram.value?.unpauseAnimations()
  }
}
</script>

<template>
  <div class="mcp-diagram mx-auto" :class="{ paused }">
    <svg
      ref="diagram"
      viewBox="0 0 490 348"
      role="img"
      aria-labelledby="mcp-title mcp-description"
    >
      <title id="mcp-title">Send a text from your AI assistant</title>
      <desc id="mcp-description">
        Claude, Codex or Antigravity sends a request through the httpSMS MCP
        server to your Android phone, which sends the text.
      </desc>
      <g fill="none" stroke="#86918c" stroke-width="2" class="connections">
        <path v-for="client in clients" :key="client.name" :d="client.route" />
        <path d="M245 118 V142" />
        <path d="M245 206 V254" />
      </g>
      <g class="messages">
        <circle
          v-for="(client, i) in clients"
          :key="client.name"
          :fill="client.color"
          r="5"
        >
          <animateMotion
            :path="`${client.route} V142`"
            :begin="`${i * 2 - 6}s`"
            dur="6s"
            calcMode="linear"
            keyPoints="0;1;1"
            keyTimes="0;0.2;1"
            repeatCount="indefinite"
          />
          <animate
            attributeName="opacity"
            :begin="`${i * 2 - 6}s`"
            dur="6s"
            values="0;1;1;0;0"
            keyTimes="0;0.02;0.18;0.2;1"
            repeatCount="indefinite"
          />
        </circle>
        <circle r="5" fill="#a6db97">
          <animateMotion
            path="M245 206 V254"
            dur="2s"
            calcMode="linear"
            keyPoints="0;0;1"
            keyTimes="0;0.7;1"
            repeatCount="indefinite"
          />
          <animate
            attributeName="opacity"
            dur="2s"
            values="0;0;1;1;0"
            keyTimes="0;0.7;0.75;0.95;1"
            repeatCount="indefinite"
          />
        </circle>
      </g>
      <g fill="currentColor" font-size="20" font-weight="500">
        <g
          v-for="client in clients"
          :key="client.name"
          :transform="`translate(${client.x}, 0)`"
        >
          <image
            :href="`/img/logos/${client.name.toLowerCase()}.svg`"
            x="-24"
            y="4"
            width="48"
            height="48"
          />
          <text y="78" text-anchor="middle">{{ client.name }}</text>
        </g>
        <rect
          x="105"
          y="146"
          width="280"
          height="56"
          rx="12"
          fill="#18261c"
          stroke="#70ab5c"
          stroke-width="1.5"
        />
        <image href="/img/logo.svg" x="125" y="154" width="40" height="40" />
        <text x="177" y="181">httpSMS MCP server</text>
        <rect x="63" y="258" width="364" height="84" rx="18" fill="#303331" />
        <path
          :d="mdiCellphone"
          transform="translate(81 279) scale(1.7)"
          fill="#a6db97"
        />
        <text x="134" y="290" fill="#b9c7bd" font-size="19">
          Your Android phone
        </text>
        <text x="134" y="319">Your order is ready for pickup.</text>
      </g>
    </svg>
    <VBtn
      class="motion-control"
      :icon="paused ? mdiPlay : mdiPause"
      :aria-label="paused ? 'Play SMS animation' : 'Pause SMS animation'"
      variant="text"
      size="small"
      @click="toggleMotion"
    />
  </div>
</template>

<style scoped>
.mcp-diagram {
  position: relative;
  max-width: 538px;
}

.mcp-diagram > svg {
  display: block;
  width: 100%;
  overflow: hidden;
}

.connections {
  stroke-dasharray: 5 5;
}

.motion-control {
  position: absolute;
  right: 0;
  bottom: 0;
}

@media (prefers-reduced-motion: no-preference) {
  .connections {
    animation: flow 0.85s linear infinite;
  }

  .paused .connections {
    animation-play-state: paused;
  }
}

@keyframes flow {
  to {
    stroke-dashoffset: -10;
  }
}

@media (prefers-reduced-motion: reduce) {
  .messages,
  .motion-control {
    display: none;
  }
}
</style>
