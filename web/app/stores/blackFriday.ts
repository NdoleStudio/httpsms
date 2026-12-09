import { defineStore } from 'pinia'
import { parseISO } from 'date-fns'
import { computed, onScopeDispose, ref } from 'vue'
import { getBlackFridayCountdown } from '../utils/black-friday'

export const useBlackFridayStore = defineStore('blackFriday', () => {
  const config = useRuntimeConfig().public.blackFriday
  const { startDate, endDate, code, discountPercent } = config
  const configured = Boolean(startDate || endDate || code)
  const start = parseISO(startDate).getTime()
  const end = parseISO(endDate).getTime()
  if (
    configured &&
    (!/(Z|[+-]\d{2}:\d{2})$/i.test(startDate) ||
      !/(Z|[+-]\d{2}:\d{2})$/i.test(endDate) ||
      !Number.isFinite(start) ||
      !Number.isFinite(end) ||
      end <= start ||
      !code.trim() ||
      !Number.isFinite(discountPercent) ||
      discountPercent <= 0 ||
      discountPercent >= 100)
  ) {
    throw new Error(
      'Invalid blackFriday config: provide timezone-qualified startDate/endDate, endDate after startDate, a code, and discountPercent between 0 and 100.',
    )
  }
  const now = ref(Date.now())
  const active = computed(
    () => configured && now.value >= start && now.value < end,
  )
  const countdown = computed(() =>
    active.value ? getBlackFridayCountdown(now.value, end) : null,
  )
  const dismissalKey = `httpsms_black_friday_${encodeURIComponent(`${startDate}_${endDate}_${code}`)}`
  let timer: ReturnType<typeof setInterval> | undefined

  if (configured && now.value < end) {
    timer = setInterval(() => {
      now.value = Date.now()
      if (now.value >= end) clearInterval(timer)
    }, 1000)
  }

  onScopeDispose(() => clearInterval(timer))

  return { active, countdown, code, discountPercent, end, dismissalKey }
})
