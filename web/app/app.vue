<script setup lang="ts">
import { useHead, useRoute } from '#imports'

// Do not load analytics or third-party integrations during an OAuth handoff.
const route = useRoute()
if (!route.path.startsWith('/oauth/') && route.query.to !== '/oauth/consent') {
  useHead({
    script: [
      { src: '/integrations.js', async: true, defer: true },
      {
        src: 'https://lmsqueezy.com/affiliate.js',
        async: true,
        defer: true,
      },
    ],
  })
}
</script>

<template>
  <NuxtLayout>
    <NuxtPage />
  </NuxtLayout>
</template>
