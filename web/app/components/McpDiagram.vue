<script setup lang="ts">
import { ref } from 'vue'
import { mdiAndroid, mdiCheckAll, mdiPause, mdiPlay } from '@mdi/js'

const clients = [
  {
    name: 'Claude',
    x: 46,
    color: '#ef8967',
    route: 'M46 90 V102 Q46 118 62 118',
  },
  { name: 'Cursor', x: 144, color: '#e2e8f0', route: 'M144 90 V118' },
  { name: 'Codex', x: 245, color: '#66bdff', route: 'M245 90 V118' },
  { name: 'Antigravity', x: 352, color: '#88dca4', route: 'M352 90 V118' },
  {
    name: 'Grok',
    x: 450,
    color: '#e2e8f0',
    route: 'M450 90 V102 Q450 118 434 118',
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
        Claude, Cursor, Codex, Antigravity, or Grok sends a request through the
        httpSMS MCP server to your Android phone, which sends the text.
      </desc>
      <g fill="none" stroke="#86918c" stroke-width="2" class="connections">
        <path v-for="client in clients" :key="client.name" :d="client.route" />
        <path d="M62 118 H245 M434 118 H245" />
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
            :path="`${client.route} H245 V142`"
            :begin="`${i * 2 - 10}s`"
            dur="10s"
            calcMode="linear"
            keyPoints="0;1;1"
            keyTimes="0;0.12;1"
            repeatCount="indefinite"
          />
          <animate
            attributeName="opacity"
            :begin="`${i * 2 - 10}s`"
            dur="10s"
            values="0;1;1;0;0"
            keyTimes="0;0.012;0.108;0.12;1"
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
            :class="{
              monochrome: client.name === 'Cursor' || client.name === 'Grok',
            }"
            x="-24"
            y="4"
            width="48"
            height="48"
          />
          <text y="78" text-anchor="middle">{{ client.name }}</text>
        </g>
        <rect
          x="149"
          y="146"
          width="192"
          height="56"
          rx="12"
          fill="#18261c"
          stroke="#70ab5c"
          stroke-width="1.5"
        />
        <image href="/img/logo.svg" x="169" y="154" width="40" height="40" />
        <text x="221" y="181">MCP server</text>
        <rect x="95" y="258" width="300" height="84" rx="18" fill="#303331" />
        <g transform="translate(113 270)">
          <rect
            width="38"
            height="60"
            rx="8"
            fill="#101d18"
            stroke="#b9c7bd"
            stroke-width="2"
          />
          <circle cx="19" cy="5" r="1.5" fill="#82958b" />
          <path
            :d="mdiAndroid"
            transform="translate(1 11) scale(1.5)"
            fill="#3ddc84"
          />
          <path
            d="M13 55 H25"
            stroke="#b9c7bd"
            stroke-width="2"
            stroke-linecap="round"
          />
        </g>
        <text x="166" y="290" fill="#b9c7bd" font-size="19">
          Your Android phone
        </text>
        <text x="166" y="319">SMS Message Sent</text>
        <path
          :d="mdiCheckAll"
          transform="translate(345 298) scale(1.2)"
          fill="#58baff"
        />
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

.monochrome {
  filter: invert(1);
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
