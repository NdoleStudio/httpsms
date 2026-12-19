<script setup lang="ts">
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
    <VCardText>
      <VSelect
        :model-value="allowance"
        :items="allowances"
        label="Messages per month"
        variant="outlined"
        :disabled="busy"
        @update:model-value="selectAllowance"
      />
      <VBtnToggle
        v-model="period"
        aria-label="Billed"
        mandatory
        color="primary"
        :disabled="busy"
      >
        <VBtn value="monthly">Monthly</VBtn>
        <VBtn value="yearly" :disabled="!yearly">Yearly</VBtn>
      </VBtnToggle>
      <p v-if="!yearly" class="text-medium-emphasis">Monthly only</p>
      <p v-if="selected" class="text-title-large my-3" aria-live="polite">
        {{ selected.name.split(' - ')[0] }}
        ${{ selected.price }}/{{ period === 'yearly' ? 'year' : 'month' }}
      </p>
      <VBtn
        color="primary"
        :loading="busy"
        :disabled="!selected"
        @click="checkout"
      >
        Continue to Stripe
      </VBtn>
    </VCardText>
  </VCard>
</template>
