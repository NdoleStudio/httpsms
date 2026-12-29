<script setup lang="ts">
import { mdiCheckCircle } from '@mdi/js'

defineProps<{
  messages: string
  support: string
}>()

const features = [
  'REST API and MCP server',
  'MMS messaging',
  'Offline notifications for your phone',
  'Forward received messages via webhook',
]
</script>

<template>
  <ul class="plan-features mt-6 pa-0 text-md-body-large text-title-medium">
    <li>
      <VIcon color="primary" :icon="mdiCheckCircle" />
      <span
        >Send or receive up to <b>{{ messages }}</b> SMS/month</span
      >
    </li>
    <li v-for="feature in [...features, support]" :key="feature">
      <VIcon color="primary" :icon="mdiCheckCircle" />
      <span>{{ feature }}</span>
    </li>
  </ul>
</template>

<style scoped>
.plan-features li {
  display: flex;
  align-items: flex-start;
  gap: 8px;
}

.plan-features li + li {
  margin-top: 8px;
}
</style>
