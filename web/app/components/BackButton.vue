<script setup lang="ts">
import { useDisplay } from 'vuetify'
import { mdiArrowLeft } from '@mdi/js'
import type { RouteLocationRaw } from 'vue-router'

const props = withDefaults(
  defineProps<{
    route?: RouteLocationRaw
    block?: boolean
  }>(),
  {
    route: undefined,
    block: false,
  },
)

const goBack = useGoBack()
const { smAndDown } = useDisplay()
</script>

<template>
  <v-btn
    variant="tonal"
    :size="smAndDown ? 'small' : 'default'"
    :block="block"
    @click="goBack(props.route)"
  >
    <v-icon :icon="mdiArrowLeft" start />
    Go Back
  </v-btn>
</template>
