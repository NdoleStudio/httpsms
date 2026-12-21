<script setup lang="ts">
import { mdiGift } from '@mdi/js'
import { computed, ref } from 'vue'

const props = defineProps<{
  plans: { id: string; name: string; messagesPerMonth: number; price: number }[]
  busy: boolean
}>()
const emit = defineEmits<{ checkout: [plan: string] }>()

const allowance = ref(5000)
const yearlyPricing = ref(false)
const allowances = computed(() =>
  props.plans
    .filter((plan) => plan.id.endsWith('-monthly'))
    .map(({ messagesPerMonth }) => ({
      title: messagesPerMonth.toLocaleString('en-US'),
      value: messagesPerMonth,
    })),
)
const yearly = computed(() =>
  props.plans.find(
    (plan) =>
      plan.messagesPerMonth === allowance.value && plan.id.endsWith('-yearly'),
  ),
)
const selected = computed(() =>
  yearlyPricing.value && yearly.value
    ? yearly.value
    : props.plans.find(
        (plan) =>
          plan.messagesPerMonth === allowance.value &&
          plan.id.endsWith('-monthly'),
      ),
)

function selectAllowance(value: number) {
  allowance.value = value
  if (!yearly.value) yearlyPricing.value = false
}

function checkout() {
  if (!props.busy && selected.value) emit('checkout', selected.value.id)
}

defineExpose({ checkout })
</script>

<template>
  <VCard>
    <VCardText class="plan-selector d-flex flex-column ga-4">
      <VSelect
        :model-value="allowance"
        :items="allowances"
        label="Messages per month"
        variant="outlined"
        hide-details
        :disabled="busy"
        @update:model-value="selectAllowance"
      />
      <div class="d-flex flex-wrap align-center justify-center ga-2">
        <div
          class="d-flex align-center ga-3 text-title-medium text-sm-headline-small"
        >
          <span :class="{ 'text-medium-emphasis': yearlyPricing }">
            Monthly
          </span>
          <VSwitch
            v-model="yearlyPricing"
            aria-label="Yearly billing"
            color="primary"
            hide-details
            :disabled="busy || !yearly"
          />
          <span :class="{ 'text-medium-emphasis': !yearlyPricing }">
            Yearly
          </span>
        </div>
        <span aria-live="polite">
          <VChip v-if="yearly" color="primary" size="small">
            <VIcon start :icon="mdiGift" size="small" />
            2 months free
          </VChip>
          <span v-else class="text-medium-emphasis">Monthly only</span>
        </span>
      </div>
      <p
        v-if="selected"
        class="d-flex align-baseline justify-space-between ma-0"
        aria-live="polite"
        aria-atomic="true"
      >
        <span class="text-title-medium"
          >{{ selected.name.split(' - ')[0] }} plan</span
        >
        <span class="text-title-large">
          ${{ selected.price
          }}<span class="text-body-medium text-medium-emphasis"
            >/{{ yearlyPricing ? 'year' : 'month' }}</span
          >
        </span>
      </p>
      <VBtn
        color="primary"
        class="text-black"
        variant="flat"
        size="large"
        :loading="busy"
        :disabled="!selected"
        @click="checkout"
      >
        Continue to Stripe
      </VBtn>
    </VCardText>
  </VCard>
</template>

<style scoped>
.plan-selector {
  font-variant-numeric: tabular-nums;
}

.v-btn:focus-visible {
  outline: 2px solid currentcolor;
  outline-offset: -4px;
}
</style>
