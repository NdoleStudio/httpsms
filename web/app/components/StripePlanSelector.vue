<script setup lang="ts">
import { computed, ref } from 'vue'

const props = defineProps<{
  plans: { id: string; name: string; messagesPerMonth: number; price: number }[]
  busy: boolean
}>()
const emit = defineEmits<{ checkout: [plan: string] }>()

const allowance = ref(5000)
const period = ref<'monthly' | 'yearly'>('monthly')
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
  period.value === 'yearly' && yearly.value
    ? yearly.value
    : props.plans.find(
        (plan) =>
          plan.messagesPerMonth === allowance.value &&
          plan.id.endsWith('-monthly'),
      ),
)

function selectAllowance(value: number) {
  allowance.value = value
  if (!yearly.value) period.value = 'monthly'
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
      <div>
        <div class="d-flex justify-space-between text-medium-emphasis mb-2">
          Billing period
          <span aria-live="polite">{{ yearly ? '' : 'Monthly only' }}</span>
        </div>
        <VBtnToggle
          v-model="period"
          role="group"
          aria-label="Billing period"
          class="w-100"
          mandatory
          border
          variant="text"
          color="blue-lighten-2"
          :disabled="busy"
        >
          <VBtn
            value="monthly"
            class="w-50"
            :aria-pressed="period === 'monthly'"
          >
            Monthly
          </VBtn>
          <VBtn
            value="yearly"
            class="w-50"
            :aria-pressed="period === 'yearly'"
            :disabled="!yearly"
          >
            Yearly
          </VBtn>
        </VBtnToggle>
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
            >/{{ period === 'yearly' ? 'year' : 'month' }}</span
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
