<script setup lang="ts">
import { mdiChevronRight, mdiClose } from '@mdi/js'
import { computed, ref, watch } from 'vue'
import { useBillingStore } from '~/stores/billing'
import { isBlackFridayEligible } from '~/utils/black-friday'

const route = useRoute()
const authStore = useAuthStore()
const billingStore = useBillingStore()
const promotion = useBlackFridayStore()
const dismissed = useCookie<boolean>(promotion.dismissalKey, {
  default: () => false,
  ...(Number.isFinite(promotion.end)
    ? { expires: new Date(promotion.end) }
    : {}),
  sameSite: 'lax',
  path: '/',
})
const eligible = computed(
  () =>
    !dismissed.value &&
    promotion.active &&
    isBlackFridayEligible(
      String(route.name),
      authStore.authStateChanged,
      authStore.authUser !== null,
      authStore.user?.subscription_name,
    ),
)
const legacyCheckout = ref(false)
watch(
  () =>
    eligible.value && authStore.user?.id === authStore.authUser?.id
      ? authStore.authUser?.id
      : undefined,
  async (id, _, onCleanup) => {
    legacyCheckout.value = false
    if (!id) return
    const request = new AbortController()
    onCleanup(() => {
      request.abort()
    })
    try {
      const status = await billingStore.getStripeBilling(request.signal)
      if (request.signal.aborted) return
      legacyCheckout.value = !status.enabled && !status.pending
    } catch (error) {
      if (!request.signal.aborted) {
        console.warn('Could not verify promotion eligibility', error)
      }
    }
  },
  { immediate: true },
)
const visible = computed(
  () => eligible.value && (!authStore.authUser || legacyCheckout.value),
)
const bannerElement = useTemplateRef<HTMLElement>('bannerElement')
const bannerHeight = ref(0)
const contentColumns = computed(() => {
  switch (route.name) {
    case 'settings':
    case 'billing':
    case 'phone-api-keys':
      return { md: 9, offsetMd: 1, xl: 8, offsetXl: 2 }
    case 'bulk-messages':
      return { md: 10, offsetMd: 1, xxl: 8, offsetXxl: 2 }
    case 'messages':
      return { md: 8, offsetMd: 2, xl: 6, offsetXl: 3 }
    default:
      return {}
  }
})
const hasPagePadding = computed(() =>
  ['settings', 'messages'].includes(String(route.name)),
)
let resizeObserver: ResizeObserver | undefined

watch(bannerElement, (element) => {
  resizeObserver?.disconnect()
  if (!element) return

  const updateHeight = () => {
    bannerHeight.value = element.getBoundingClientRect().height
  }
  updateHeight()
  resizeObserver = new ResizeObserver(updateHeight)
  resizeObserver.observe(element)
})

onBeforeUnmount(() => {
  resizeObserver?.disconnect()
})
</script>

<template>
  <v-layout-item
    v-if="visible"
    position="top"
    :order="-1"
    :size="bannerHeight"
    model-value
  >
    <div ref="bannerElement">
      <v-toolbar
        class="black-friday-banner"
        color="transparent"
        tag="aside"
        aria-label="Black Friday promotion"
        flat
      >
        <v-container fluid class="py-0" :class="{ 'px-0': !hasPagePadding }">
          <v-container :class="route.name === 'settings' ? 'pa-0' : 'py-0'">
            <v-row class="my-0">
              <v-col cols="12" v-bind="contentColumns" class="py-3">
                <div class="d-flex align-center ga-3">
                  <div
                    class="black-friday-banner-offer d-flex align-center ga-3"
                  >
                    <strong class="text-warning text-uppercase"
                      >Black Friday</strong
                    >
                    <span>
                      Get
                      <strong>{{ promotion.discountPercent }}% off</strong> the
                      yearly plans with discount code
                      <strong class="text-warning">{{ promotion.code }}</strong>
                      at checkout.
                    </span>
                    <v-btn
                      to="/billing"
                      class="d-none d-sm-inline-flex"
                      color="warning"
                      size="small"
                      :append-icon="mdiChevronRight"
                    >
                      Use now
                    </v-btn>
                  </div>
                  <div
                    class="black-friday-banner-timer d-none d-sm-block text-right"
                  >
                    <strong
                      class="text-no-wrap"
                      role="timer"
                      aria-label="Time remaining"
                      aria-live="off"
                    >
                      {{ promotion.countdown }}
                    </strong>
                  </div>
                  <v-btn
                    :icon="mdiClose"
                    class="align-self-start align-self-sm-center flex-shrink-0"
                    color="error"
                    density="compact"
                    size="small"
                    variant="text"
                    aria-label="Dismiss Black Friday promotion"
                    @click="dismissed = true"
                  />
                </div>
              </v-col>
            </v-row>
          </v-container>
        </v-container>
      </v-toolbar>
    </div>
  </v-layout-item>
</template>

<style scoped>
.black-friday-banner {
  background: linear-gradient(110deg, #090909 40%, #10545b);
}

.black-friday-banner :deep([class~='v-toolbar__content']) {
  height: auto !important;
  min-height: 64px;
}

.black-friday-banner-offer {
  flex: 1;
  flex-wrap: wrap;
  min-width: 0;
}

.black-friday-banner-timer {
  font-variant-numeric: tabular-nums;
}
</style>
