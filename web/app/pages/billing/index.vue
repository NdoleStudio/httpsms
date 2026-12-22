<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { useRoute } from '#imports'
import type { StripeBilling, SubscriptionPayment } from '~/stores/billing'
import {
  mdiAlert,
  mdiArrowLeft,
  mdiCallMade,
  mdiCallReceived,
  mdiCheck,
  mdiDownloadOutline,
  mdiInvoice,
} from '@mdi/js'
import type {
  EntitiesUser,
  RequestsUserPaymentInvoice,
} from '~~/shared/types/api'

import { countries, getStateOptions } from '~/utils/countries'
import { getApiErrorMessage } from '~/utils/api-error'
import { getBlackFridayCheckoutUrl } from '~/utils/black-friday'

definePageMeta({
  middleware: ['auth'],
})

useHead({
  title: 'Usage & Billing - httpSMS',
})

const config = useRuntimeConfig()
const route = useRoute()
const { lgAndUp } = useVDisplay()
const authStore = useAuthStore()
const { apiFetch } = useApi()
const billingUser = ref<EntitiesUser | null>(null)
const accountId = computed(() => {
  const id = authStore.authUser?.id
  return !authStore.user || authStore.user.id === id ? id : undefined
})
const billingAccount = computed(() => {
  const user = authStore.user
  if (!user || user.id !== accountId.value) return null
  const confirmed = billingUser.value
  if (!confirmed || confirmed.id !== user.id) return user
  if (
    confirmed.subscription_name === 'free' &&
    confirmed.subscription_id == null
  )
    return confirmed
  return confirmed.subscription_id === user.subscription_id ? confirmed : user
})
watch(
  () => authStore.user,
  (account) => {
    if (
      account?.subscription_status === 'cancelled' ||
      account?.subscription_name === 'free'
    ) {
      billingUser.value = null
    }
  },
)
const promotion = useBlackFridayStore()
const billingStore = useBillingStore()
const notificationsStore = useNotificationsStore()
const { formatDecimal, formatTimestamp } = useFilters()

const loading = ref(true)
const dialog = ref(false)
const cancellationPending = ref(false)
const cancellingSubscription = ref(false)
let billingPageActive = true
let stopCancellationWait: (() => void) | undefined
let cancellationRefresh: AbortController | undefined

onBeforeUnmount(() => {
  billingPageActive = false
  cancellationRefresh?.abort()
  stopCancellationWait?.()
})

watch(
  [() => authStore.user?.id, () => authStore.user?.subscription_id],
  ([id], [previousId]) => {
    if (!id && previousId === authStore.authUser?.id) resetBilling()
    billingUser.value = null
    cancellationPending.value = false
    cancellationRefresh?.abort()
    stopCancellationWait?.()
  },
  { flush: 'sync' },
)
const subscriptionInvoiceDialog = ref(false)
interface InvoiceHistory {
  provider: 'lemon' | 'stripe'
  payments: SubscriptionPayment[]
  loading: boolean
  error: string
}
const invoiceHistories = ref<InvoiceHistory[]>([])
const visibleHistories = computed(() =>
  invoiceHistories.value.filter(
    (history) =>
      history.provider === 'lemon' ||
      history.loading ||
      history.error ||
      history.payments.length,
  ),
)
const selectedPayment = ref<SubscriptionPayment | null>(null)
const invoiceFormName = ref('')
const invoiceFormAddress = ref('')
const invoiceFormCity = ref('')
const invoiceFormState = ref('')
const invoiceFormZipCode = ref('')
const invoiceFormCountry = ref('')
const invoiceFormNotes = ref('')
const errorMessages = ref(new Map<string, string>())

type PaymentPlan = {
  name: string
  id: string
  legacy?: { id: string; name: string }
  price: number
  messagesPerMonth: number
}

const freePlan: PaymentPlan = {
  name: 'Free',
  id: 'free',
  messagesPerMonth: 200,
  price: 0,
}
const plans: PaymentPlan[] = [
  freePlan,
  {
    name: '5k - Monthly',
    id: '5k-monthly',
    legacy: { id: 'pro-monthly', name: 'PRO - Monthly' },
    messagesPerMonth: 5000,
    price: 10,
  },
  {
    name: '5k - Yearly',
    id: '5k-yearly',
    legacy: { id: 'pro-yearly', name: 'PRO - Yearly' },
    messagesPerMonth: 5000,
    price: 100,
  },
  {
    name: '10k - Monthly',
    id: '10k-monthly',
    legacy: { id: 'ultra-monthly', name: 'Ultra - Monthly' },
    messagesPerMonth: 10000,
    price: 20,
  },
  {
    name: '10k - Yearly',
    id: '10k-yearly',
    legacy: { id: 'ultra-yearly', name: 'Ultra - Yearly' },
    messagesPerMonth: 10000,
    price: 200,
  },
  {
    name: '20k - Monthly',
    id: '20k-monthly',
    messagesPerMonth: 20000,
    price: 35,
  },
  {
    name: '20k - Yearly',
    id: '20k-yearly',
    messagesPerMonth: 20000,
    price: 350,
  },
  {
    name: '50k - Monthly',
    id: '50k-monthly',
    messagesPerMonth: 50000,
    price: 89,
  },
  {
    name: '100k - Monthly',
    id: '100k-monthly',
    messagesPerMonth: 100000,
    price: 175,
  },
  {
    name: '200k - Monthly',
    id: '200k-monthly',
    messagesPerMonth: 200000,
    price: 350,
  },
  {
    name: 'PRO - Lifetime',
    id: 'pro-lifetime',
    messagesPerMonth: 10000,
    price: 1000,
  },
]

const plan = computed<PaymentPlan>(() => {
  const id = billingAccount.value?.subscription_name || 'free'
  const match = plans.find(
    (entry) => entry.id === id || entry.legacy?.id === id,
  )
  if (!match) return freePlan
  return match.legacy?.id === id ? { ...match, ...match.legacy } : match
})

const isOnFreePlan = computed(() => plan.value.id === 'free')
const blackFridayDiscountAvailable = computed(
  () => billingAccount.value?.subscription_name === 'free' && promotion.active,
)
const isOnLifetimePlan = computed(() => plan.value.id === 'pro-lifetime')
const subscriptionIsCancelled = computed(
  () => billingAccount.value?.subscription_status === 'cancelled',
)

const stripe = ref<StripeBilling>()
const selector = ref<{ checkout: () => void } | null>(null)
const submitting = ref(false)
const sessionError = ref('')
const statusFailed = ref(false)
const awaitingPayment = ref(false)
const legacyCheckout = computed(
  () =>
    !!billingAccount.value &&
    stripe.value?.enabled === false &&
    !stripe.value.pending &&
    !billingAccount.value.subscription_id?.startsWith('sub_'),
)
const legacySubscription = computed(() => {
  const id = billingAccount.value?.subscription_id
  return !!id && !id.startsWith('sub_')
})
const canManage = computed(
  () =>
    stripe.value?.enabled &&
    stripe.value.portal &&
    !isOnLifetimePlan.value &&
    !!billingAccount.value &&
    (!billingAccount.value.subscription_id ||
      billingAccount.value.subscription_id.startsWith('sub_')),
)
const canCheckout = computed(
  () =>
    stripe.value?.enabled &&
    stripe.value.checkout &&
    !awaitingPayment.value &&
    !!billingAccount.value &&
    isOnFreePlan.value &&
    !billingAccount.value.subscription_id,
)

const invoiceStateOptions = computed(() =>
  getStateOptions(invoiceFormCountry.value),
)

const totalMessages = computed(() => {
  if (!billingStore.billingUsage) return 0
  return (
    billingStore.billingUsage.sent_messages +
    billingStore.billingUsage.received_messages
  )
})

const checkoutURL = computed(() => {
  const url = new URL(config.public.checkoutUrl as string)
  const user = authStore.authUser
  if (user) {
    url.searchParams.append('checkout[custom][user_id]', user.id)
    if (user.email) {
      url.searchParams.append('checkout[email]', user.email)
    }
    if (user.displayName) {
      url.searchParams.append('checkout[name]', user.displayName)
    }
  }
  return getBlackFridayCheckoutUrl(
    url,
    billingAccount.value?.subscription_name,
    promotion.active,
    promotion.code,
  )
})

const enterpriseCheckoutURL = computed(() => {
  const url = new URL(config.public.enterpriseCheckoutUrl as string)
  const user = authStore.authUser
  if (user) {
    url.searchParams.append('checkout[custom][user_id]', user.id)
    if (user.email) {
      url.searchParams.append('checkout[email]', user.email)
    }
    if (user.displayName) {
      url.searchParams.append('checkout[name]', user.displayName)
    }
  }
  return getBlackFridayCheckoutUrl(
    url,
    billingAccount.value?.subscription_name,
    promotion.active,
    promotion.code,
  )
})

type StripeReturn = 'success' | 'portal'

let session = new AbortController()
let poll: ReturnType<typeof setTimeout> | undefined
let loadingAccount: AbortSignal | undefined
let providerRequest = 0
let invoiceSession = new AbortController()

function resetProvider() {
  clearTimeout(poll)
  providerRequest++
  stripe.value = undefined
  statusFailed.value = false
  awaitingPayment.value = false
  invoiceSession.abort()
  invoiceSession = new AbortController()
  invoiceHistories.value = []
  selectedPayment.value = null
  subscriptionInvoiceDialog.value = false
}

watch(
  [
    () => billingAccount.value?.subscription_id,
    () => billingAccount.value?.subscription_name,
    () => billingAccount.value?.subscription_status,
  ],
  () => {
    resetProvider()
    if (!loadingAccount && !session.signal.aborted && billingAccount.value) {
      void refreshProvider(session.signal)
    }
  },
)

function resetBilling() {
  session.abort()
  resetProvider()
  billingStore.billingUsage = null
  billingStore.billingUsageHistory = []
  sessionError.value = ''
  submitting.value = false
  dialog.value = false
}

async function loadData(returnFrom?: StripeReturn) {
  resetBilling()
  if (!accountId.value) return
  session = new AbortController()
  const { signal } = session
  loading.value = true
  try {
    if (!(await loadAccount(signal))) return
    await Promise.all([
      refreshProvider(signal, returnFrom),
      billingStore.loadBillingUsage(signal),
      billingStore.loadBillingUsageHistory(signal),
    ])
  } catch (error) {
    if (!signal.aborted) {
      notificationsStore.addNotification({
        message: getApiErrorMessage(
          error,
          'Could not load your billing details.',
        ),
        type: 'error',
      })
    }
  } finally {
    if (!signal.aborted) loading.value = false
  }
}

async function loadAccount(signal: AbortSignal) {
  loadingAccount = signal
  try {
    await authStore.loadUser(signal)
    if (signal.aborted) return false
    if (!billingAccount.value) throw new Error('Billing account unavailable')
    return true
  } catch (error) {
    if (signal.aborted) return false
    resetProvider()
    statusFailed.value = true
    throw error
  } finally {
    if (loadingAccount === signal) loadingAccount = undefined
  }
}

async function refreshProvider(
  signal: AbortSignal,
  returnFrom?: StripeReturn,
  retries = 5,
) {
  const request = ++providerRequest
  const status = await billingStore
    .getStripeBilling(signal)
    .catch(() => undefined)
  if (signal.aborted || request !== providerRequest) return
  stripe.value = status
  statusFailed.value =
    !status && (!legacySubscription.value || subscriptionIsCancelled.value)
  const canPoll = status?.enabled === true && retries > 0
  awaitingPayment.value =
    !!status?.pending ||
    (canPoll &&
      returnFrom === 'success' &&
      (!status.portal || isOnFreePlan.value))
  if (canPoll && (awaitingPayment.value || returnFrom === 'portal')) {
    poll = setTimeout(() => {
      void pollBilling(signal, returnFrom, retries - 1)
    }, 2000)
  }
  await Promise.all([
    legacySubscription.value && loadSubscriptionInvoices('lemon'),
    (status?.invoices || canManage.value) && loadSubscriptionInvoices('stripe'),
  ])
}

async function pollBilling(
  signal: AbortSignal,
  returnFrom: StripeReturn | undefined,
  retries: number,
) {
  try {
    if (await loadAccount(signal)) {
      await refreshProvider(signal, returnFrom, retries)
    }
  } catch (error) {
    if (signal.aborted) return
    resetProvider()
    statusFailed.value = true
    notificationsStore.addNotification({
      message: getApiErrorMessage(
        error,
        'Could not refresh your billing details.',
      ),
      type: 'error',
    })
  }
}

async function loadSubscriptionInvoices(
  provider: InvoiceHistory['provider'],
  retry = false,
) {
  let history = invoiceHistories.value.find(
    (item) => item.provider === provider,
  )
  if (history && (!retry || history.loading)) return
  if (!history) {
    history = reactive<InvoiceHistory>({
      provider,
      payments: [],
      loading: false,
      error: '',
    })
    invoiceHistories.value.push(history)
  }
  const { signal } = invoiceSession
  history.error = ''
  history.loading = true
  try {
    const result =
      provider === 'lemon'
        ? (await billingStore.indexSubscriptionPayments()).data
        : await billingStore.getStripeInvoices(signal)
    if (!signal.aborted) history.payments = result
  } catch (error) {
    if (!signal.aborted) {
      history.error = getApiErrorMessage(error, 'Could not load your invoices.')
    }
  } finally {
    if (!signal.aborted) history.loading = false
  }
}

async function openStripe(planId?: string) {
  const allowed = planId ? canCheckout : canManage
  if (submitting.value || !allowed.value) return
  const { signal } = session
  submitting.value = true
  sessionError.value = ''
  try {
    const url = planId
      ? await billingStore.startStripeCheckout(planId)
      : await billingStore.openStripePortal()
    if (signal.aborted) return
    if (allowed.value) window.location.assign(url)
    else submitting.value = false
  } catch (error) {
    if (signal.aborted) return
    sessionError.value = getApiErrorMessage(
      error,
      'We could not open Stripe. Please try again.',
    )
    submitting.value = false
  }
}

async function updateDetails() {
  if (!legacySubscription.value) return
  const subscription = billingAccount.value?.subscription_id
  const { signal } = session
  loading.value = true
  try {
    const url = await billingStore.getSubscriptionUpdateLink()
    if (signal.aborted) return
    if (subscription === billingAccount.value?.subscription_id) {
      window.location.assign(url)
    } else {
      loading.value = false
    }
  } catch (error: unknown) {
    if (signal.aborted) return
    notificationsStore.addNotification({
      message: getApiErrorMessage(
        error,
        'We could not redirect you to the subscription update portal.',
      ),
      type: 'error',
    })
    loading.value = false
  }
}

async function cancelPlan() {
  loading.value = true
  cancellingSubscription.value = true
  cancellationPending.value = true
  cancellationRefresh = new AbortController()
  const signal = cancellationRefresh.signal
  const accountId = authStore.user?.id
  const accountActive = () =>
    billingPageActive && !signal.aborted && authStore.user?.id === accountId
  const deadline = Date.now() + 10000
  let timeout: ReturnType<typeof setTimeout> | undefined
  let cancellationRequested = false
  try {
    await Promise.race([
      (async () => {
        await billingStore.cancelSubscription()
        if (!accountActive()) return
        cancellationRequested = true
        while (accountActive() && Date.now() < deadline) {
          const response = await apiFetch<{ data: EntitiesUser }>(
            '/v1/users/me',
            {
              signal,
            },
          )
          if (!accountActive()) return
          if (
            response.data.subscription_status === 'cancelled' ||
            response.data.subscription_name === 'free'
          ) {
            billingUser.value = response.data
            cancellationPending.value = false
            return
          }
          const remaining = deadline - Date.now()
          if (remaining <= 0) return
          await new Promise((resolve) =>
            setTimeout(resolve, Math.min(1000, remaining)),
          )
        }
      })(),
      new Promise<void>((resolve) => {
        stopCancellationWait = resolve
        timeout = setTimeout(resolve, 10000)
      }),
    ])
    if (!accountActive()) return
    if (cancellationPending.value) {
      notificationsStore.addNotification({
        message:
          'Cancellation is in progress. Please check your billing status shortly.',
        type: 'info',
      })
    } else {
      notificationsStore.addNotification({
        message: 'Subscription cancelled successfully',
        type: 'success',
      })
    }
  } catch (error: unknown) {
    if (!accountActive()) return
    if (!cancellationRequested) cancellationPending.value = false
    notificationsStore.addNotification({
      message: cancellationRequested
        ? `Your subscription was cancelled, but we could not refresh your billing details. ${getApiErrorMessage(error, 'Please try again later.')}`
        : getApiErrorMessage(error, 'We could not cancel your subscription.'),
      type: 'error',
    })
  } finally {
    clearTimeout(timeout)
    cancellationRefresh.abort()
    cancellationRefresh = undefined
    stopCancellationWait = undefined
    dialog.value = false
    loading.value = false
    cancellingSubscription.value = false
  }
}

async function generateInvoice() {
  if (!legacySubscription.value || !selectedPayment.value) return
  errorMessages.value = new Map()
  loading.value = true
  try {
    await billingStore.generateSubscriptionPaymentInvoice(
      selectedPayment.value?.id || '',
      {
        name: invoiceFormName.value,
        address: invoiceFormAddress.value,
        city: invoiceFormCity.value,
        state: invoiceFormState.value,
        zip_code: invoiceFormZipCode.value,
        country: invoiceFormCountry.value,
        notes: invoiceFormNotes.value,
      } as RequestsUserPaymentInvoice,
    )
    subscriptionInvoiceDialog.value = false
  } catch (error: unknown) {
    if (error instanceof Map) {
      errorMessages.value = error
    }
  } finally {
    loading.value = false
  }
}

function showInvoiceDialog(payment: SubscriptionPayment) {
  selectedPayment.value = payment
  subscriptionInvoiceDialog.value = true
}

watch(accountId, () => loadData(), { flush: 'sync' })
onMounted(() => {
  const marker = route.query.stripe
  return loadData(
    marker === 'success' || marker === 'portal' ? marker : undefined,
  )
})
onBeforeUnmount(resetBilling)
</script>

<template>
  <VContainer fluid class="px-0 pt-0" :class="{ 'fill-height': lgAndUp }">
    <div class="w-100 h-100">
      <VAppBar>
        <VBtn icon to="/threads">
          <VIcon :icon="mdiArrowLeft" />
        </VBtn>
        <VToolbarTitle>Account Usage</VToolbarTitle>
        <VProgressLinear
          color="primary"
          :active="loading"
          :indeterminate="loading"
          absolute
          location="bottom"
        />
      </VAppBar>
      <VContainer>
        <VRow>
          <VCol cols="12" md="9" offset-md="1" xl="8" offset-xl="2">
            <!-- Current Plan -->
            <h4 class="text-headline-large mb-3 mt-0">Current Plan</h4>
            <VRow v-if="billingAccount">
              <VCol md="6">
                <VAlert
                  v-if="
                    cancellationPending &&
                    !dialog &&
                    !subscriptionIsCancelled &&
                    !isOnFreePlan
                  "
                  type="info"
                  :icon="false"
                  variant="tonal"
                  prominent
                >
                  <h1 class="text-title-large mt-0 mb-0 font-weight-bold">
                    Cancellation in progress
                  </h1>
                  <p class="text-medium-emphasis mt-1 mb-0">
                    Your billing details are still updating.
                  </p>
                </VAlert>
                <VAlert
                  v-else
                  type="info"
                  :icon="false"
                  variant="tonal"
                  prominent
                >
                  <div>
                    <h1
                      class="text-title-large mt-0 mb-0 font-weight-bold text-uppercase"
                    >
                      <span v-if="isOnFreePlan">{{ plan.name }}</span>
                      <span v-else-if="subscriptionIsCancelled">
                        <span class="text-warning">{{ plan.name }}</span> → Free
                      </span>
                      <span v-else>{{ plan.name }}</span>
                    </h1>
                    <p
                      v-if="
                        !isOnFreePlan &&
                        !isOnLifetimePlan &&
                        !subscriptionIsCancelled
                      "
                      class="text-medium-emphasis mt-1"
                    >
                      <template v-if="legacySubscription">
                        Your next bill is for <b>${{ plan.price }}</b> on
                      </template>
                      <template v-else>
                        Base price: <b>${{ plan.price }}</b
                        >. Renews on
                      </template>
                      <b>{{
                        new Date(
                          billingAccount.subscription_renews_at!,
                        ).toLocaleDateString()
                      }}</b>
                    </p>
                    <p v-if="isOnLifetimePlan" class="text-medium-emphasis">
                      You are on the life time plan which costs
                      <b>${{ plan.price }}</b>
                    </p>
                    <p
                      v-else-if="subscriptionIsCancelled"
                      class="text-medium-emphasis"
                    >
                      You will be downgraded to the <b>FREE</b> plan on
                      <b>{{
                        new Date(
                          billingAccount.subscription_ends_at!,
                        ).toLocaleDateString()
                      }}</b>
                    </p>
                    <p v-else class="text-medium-emphasis mt-1">
                      {{ formatDecimal(totalMessages) }}/{{
                        formatDecimal(plan.messagesPerMonth)
                      }}
                      messages
                    </p>
                  </div>
                  <div class="d-flex flex-wrap ga-2 mb-1 mt-1">
                    <VBtn
                      v-if="canManage"
                      color="primary"
                      :loading="submitting"
                      @click="openStripe()"
                    >
                      Manage billing
                    </VBtn>
                    <VBtn
                      v-if="canCheckout"
                      color="primary"
                      :loading="submitting"
                      @click="selector?.checkout()"
                    >
                      Upgrade Plan
                    </VBtn>
                    <VBtn
                      v-else-if="
                        legacySubscription &&
                        !subscriptionIsCancelled &&
                        !isOnFreePlan &&
                        !isOnLifetimePlan
                      "
                      color="primary"
                      :loading="loading"
                      @click="updateDetails"
                    >
                      Update Plan
                    </VBtn>
                    <VBtn
                      v-else-if="legacyCheckout && !isOnLifetimePlan"
                      color="primary"
                      :href="checkoutURL"
                    >
                      Upgrade Plan
                    </VBtn>
                    <VSpacer />
                    <VDialog
                      v-if="
                        legacySubscription &&
                        (dialog ||
                          (!subscriptionIsCancelled &&
                            !isOnFreePlan &&
                            !isOnLifetimePlan))
                      "
                      v-model="dialog"
                      :persistent="cancellingSubscription"
                      max-width="590"
                      opacity="0.9"
                    >
                      <template #activator="{ props: activatorProps }">
                        <VBtn
                          v-bind="activatorProps"
                          color="error"
                          variant="text"
                        >
                          Cancel Plan
                        </VBtn>
                      </template>
                      <VCard>
                        <VCardText class="pt-4">
                          <h2 class="text-headline-medium mt-0 mb-2">
                            Are you sure you want to cancel your subscription?
                          </h2>
                          <p class="text-medium-emphasis">
                            You will be downgraded to the free plan at the end
                            of the current billing period on
                            <b>{{
                              new Date(
                                billingAccount.subscription_renews_at!,
                              ).toLocaleDateString()
                            }}</b>
                          </p>
                        </VCardText>
                        <VCardActions class="mt-n6 px-6 pb-6">
                          <VBtn
                            color="primary"
                            variant="flat"
                            :disabled="cancellingSubscription"
                            @click="dialog = false"
                          >
                            Keep Subscription
                          </VBtn>
                          <VSpacer />
                          <VBtn
                            v-if="!isOnFreePlan"
                            variant="text"
                            :loading="cancellingSubscription"
                            color="error"
                            @click="legacySubscription && cancelPlan()"
                          >
                            Cancel Plan
                          </VBtn>
                        </VCardActions>
                      </VCard>
                    </VDialog>
                  </div>
                </VAlert>
              </VCol>
            </VRow>

            <VAlert
              v-if="
                statusFailed ||
                (stripe &&
                  !legacyCheckout &&
                  !legacySubscription &&
                  !canManage &&
                  !canCheckout &&
                  !awaitingPayment)
              "
              type="warning"
              variant="tonal"
              class="mt-4"
            >
              Billing is currently unavailable.
              <VBtn variant="text" @click="loadData()">Retry</VBtn>
            </VAlert>
            <VAlert
              v-else-if="awaitingPayment"
              type="info"
              variant="tonal"
              class="mt-4"
            >
              <template v-if="stripe?.enabled">
                Payment confirmation is pending. Your plan will update after
                Stripe confirms payment.
              </template>
              <template v-else>
                Checkout is blocked by an unresolved Stripe reservation. Check
                again later or contact support if the issue persists.
              </template>
              <VBtn
                v-if="stripe?.pending"
                variant="text"
                :disabled="submitting"
                @click="loadData()"
              >
                Check status
              </VBtn>
            </VAlert>
            <VAlert
              v-if="sessionError"
              type="error"
              variant="tonal"
              class="mt-4"
            >
              {{ sessionError }}
            </VAlert>

            <template v-if="canCheckout || (legacyCheckout && isOnFreePlan)">
              <h2 id="upgrade-plan" class="text-headline-large mt-4 mb-2">
                Upgrade Plan
              </h2>
              <VRow v-if="canCheckout">
                <VCol cols="12" md="6">
                  <StripePlanSelector
                    ref="selector"
                    :plans="plans"
                    :busy="submitting"
                    @checkout="openStripe"
                  />
                </VCol>
              </VRow>
              <VRow v-else>
                <VCol cols="12" md="6">
                  <VCard :href="checkoutURL" link>
                    <VCardText>
                      <VRow align="center">
                        <VCol class="flex-grow-1 flex-shrink-1">
                          <h1
                            class="text-title-large font-weight-bold text-uppercase mt-3"
                          >
                            Pro Plan
                          </h1>
                          <p class="text-medium-emphasis">
                            Send and receive 5,000 to 20,000 messages per month
                          </p>
                          <p
                            v-if="blackFridayDiscountAvailable"
                            class="mb-0 text-warning"
                          >
                            Or
                            <strong
                              >${{
                                formatDecimal(
                                  100 * (1 - promotion.discountPercent / 100),
                                )
                              }}/year</strong
                            >
                            with code <strong>{{ promotion.code }}</strong>.
                          </p>
                        </VCol>
                        <VCol class="flex-grow-0 flex-shrink-0 text-center">
                          <span class="text-headline-medium">$10</span>/month
                        </VCol>
                      </VRow>
                    </VCardText>
                  </VCard>
                </VCol>
                <VCol cols="12" md="6">
                  <VCard :href="enterpriseCheckoutURL" link>
                    <VCardText>
                      <VRow align="center">
                        <VCol class="flex-grow-1 flex-shrink-1">
                          <h1
                            class="text-title-large font-weight-bold text-uppercase mt-3"
                          >
                            Enterprise Plan
                          </h1>
                          <p class="text-medium-emphasis">
                            Send and receive 50,000 to 200,000 messages per
                            month
                          </p>
                        </VCol>
                        <VCol class="flex-grow-0 flex-shrink-0 text-center">
                          <span class="text-headline-medium">$89</span>/month
                        </VCol>
                      </VRow>
                    </VCardText>
                  </VCard>
                </VCol>
              </VRow>
            </template>

            <!-- Overview -->
            <h4 class="text-headline-large mb-3 mt-8">Overview</h4>
            <p class="text-medium-emphasis">
              This is the summary of the sent messages and received messages
              from
              <v-code v-if="billingStore.billingUsage" class="font-weight-bold">
                <BillingDateOrdinal
                  :value="billingStore.billingUsage.start_timestamp"
                />
              </v-code>
              to
              <v-code v-if="billingStore.billingUsage" class="font-weight-bold">
                <BillingDateOrdinal
                  :value="billingStore.billingUsage.end_timestamp"
                /> </v-code
              >.
            </p>
            <VRow v-if="billingStore.billingUsage">
              <VCol cols="12" md="6">
                <VAlert
                  type="info"
                  variant="tonal"
                  :icon="mdiCallMade"
                  prominent
                >
                  <h2 class="text-headline-large my-0">
                    {{ formatDecimal(billingStore.billingUsage.sent_messages) }}
                  </h2>
                  <p class="text-medium-emphasis mt-n1">Messages Sent</p>
                </VAlert>
              </VCol>
              <VCol cols="12" md="6">
                <VAlert
                  type="warning"
                  variant="tonal"
                  :icon="mdiCallReceived"
                  prominent
                >
                  <h2 class="text-headline-large font-weight-bold my-0">
                    {{
                      formatDecimal(billingStore.billingUsage.received_messages)
                    }}
                  </h2>
                  <p class="text-medium-emphasis mt-n1">Messages Received</p>
                </VAlert>
              </VCol>
            </VRow>

            <!-- Subscription Payments -->
            <h4
              v-if="visibleHistories.length"
              class="text-headline-large mb-3 mt-8"
            >
              Subscription Payments
            </h4>
            <div
              v-for="history in visibleHistories"
              :key="history.provider"
              class="mb-4"
            >
              <p
                v-if="history.provider === 'lemon'"
                class="text-medium-emphasis"
              >
                This is a list of your last 10 subscription payments made using
                our payment provider
                <a
                  class="text-decoration-none"
                  href="https://www.lemonsqueezy.com"
                >
                  Lemon Squeezy</a
                >.
              </p>
              <p v-else class="text-medium-emphasis">
                Your most recent subscription payments through Stripe.
              </p>
              <VAlert
                v-if="history.error"
                type="warning"
                variant="tonal"
                class="mt-4"
              >
                {{ history.error }}
                <VBtn
                  variant="text"
                  @click="loadSubscriptionInvoices(history.provider, true)"
                >
                  Retry
                </VBtn>
              </VAlert>
              <VProgressCircular
                v-if="history.loading"
                :size="20"
                :width="2"
                color="primary"
                indeterminate
              />
              <VTable v-if="history.payments.length">
                <thead>
                  <tr class="text-uppercase">
                    <th v-if="lgAndUp" class="text-left">ID</th>
                    <th class="text-left">Timestamp</th>
                    <th class="text-left">Status</th>
                    <th v-if="lgAndUp" class="text-left">Tax</th>
                    <th class="text-left">Total</th>
                    <th></th>
                  </tr>
                </thead>
                <tbody>
                  <tr v-for="payment in history.payments" :key="payment.id">
                    <td v-if="lgAndUp">{{ payment.id }}</td>
                    <td>
                      {{ formatTimestamp(payment.attributes.created_at) }}
                    </td>
                    <td>
                      <VChip
                        v-if="payment.attributes.status === 'paid'"
                        color="success"
                      >
                        <template #prepend>
                          <VIcon size="small" :icon="mdiCheck" />
                        </template>
                        {{ payment.attributes.status_formatted }}
                      </VChip>
                      <VChip v-else color="error">
                        <template #prepend>
                          <VIcon size="small" :icon="mdiAlert" />
                        </template>
                        {{ payment.attributes.status_formatted }}
                      </VChip>
                    </td>
                    <td v-if="lgAndUp">
                      {{ payment.attributes.tax_formatted }}
                    </td>
                    <td class="font-weight-bold">
                      {{ payment.attributes.total_formatted }}
                      <div
                        v-if="!lgAndUp"
                        class="text-body-small font-weight-regular"
                      >
                        Tax: {{ payment.attributes.tax_formatted }}
                      </div>
                    </td>
                    <td class="text-right">
                      <VBtn
                        v-if="history.provider === 'lemon'"
                        color="primary"
                        size="small"
                        @click="showInvoiceDialog(payment)"
                      >
                        <VIcon start :icon="mdiInvoice" />
                        Invoice
                      </VBtn>
                      <VBtn
                        v-else-if="payment.pdf"
                        color="primary"
                        size="small"
                        :href="payment.pdf"
                        target="_blank"
                        rel="noopener noreferrer"
                      >
                        <VIcon start :icon="mdiDownloadOutline" />
                        Download Invoice
                      </VBtn>
                      <span v-else class="text-medium-emphasis">
                        PDF unavailable
                      </span>
                    </td>
                  </tr>
                </tbody>
              </VTable>
            </div>

            <!-- Usage History -->
            <h4 class="text-headline-large mb-3 mt-8">Usage History</h4>
            <p class="text-medium-emphasis">
              Summary of all the sent and received messages in the past 12
              billing periods
            </p>
            <VTable density="comfortable">
              <thead>
                <tr class="text-uppercase text-medium-emphasis">
                  <th class="text-left">Start Date</th>
                  <th class="text-left">End Date</th>
                  <th class="text-left">
                    Sent
                    <span v-if="lgAndUp">Messages</span>
                  </th>
                  <th class="text-left">
                    Received
                    <span v-if="lgAndUp">Messages</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                <tr
                  v-for="billingUsage in billingStore.billingUsageHistory"
                  :key="billingUsage.id"
                >
                  <td>
                    <BillingDateOrdinal :value="billingUsage.start_timestamp" />
                  </td>
                  <td>
                    <BillingDateOrdinal :value="billingUsage.end_timestamp" />
                  </td>
                  <td>{{ formatDecimal(billingUsage.sent_messages) }}</td>
                  <td>{{ billingUsage.received_messages }}</td>
                </tr>
              </tbody>
            </VTable>
          </VCol>
        </VRow>
      </VContainer>
    </div>

    <!-- Invoice Dialog -->
    <VDialog
      v-if="legacySubscription"
      v-model="subscriptionInvoiceDialog"
      persistent
      max-width="600"
      opacity="0.9"
    >
      <VCard>
        <VCardTitle class="text-headline-large">Generate Invoice</VCardTitle>
        <VCardSubtitle class="mt-n1">
          Create an invoice for your
          <b>{{ selectedPayment?.attributes.total_formatted }}</b> payment on
          {{ formatTimestamp(selectedPayment?.attributes.created_at ?? '') }}
        </VCardSubtitle>
        <VCardText class="pb-0">
          <VContainer>
            <VRow>
              <VCol cols="12">
                <VTextField
                  v-model="invoiceFormName"
                  density="compact"
                  color="primary"
                  :disabled="loading"
                  :error="errorMessages.has('name')"
                  :error-messages="errorMessages.get('name')"
                  label="Name"
                  placeholder="e.g Acme Corporation"
                  persistent-placeholder
                  variant="outlined"
                />
              </VCol>
              <VCol cols="12">
                <VTextField
                  v-model="invoiceFormAddress"
                  density="compact"
                  color="primary"
                  :disabled="loading"
                  :error="errorMessages.has('address')"
                  :error-messages="errorMessages.get('address')"
                  label="Address"
                  placeholder="e.g 221B Baker Street"
                  persistent-placeholder
                  variant="outlined"
                />
              </VCol>
            </VRow>
            <VRow>
              <VCol cols="6">
                <VTextField
                  v-model="invoiceFormCity"
                  density="compact"
                  :disabled="loading"
                  :error="errorMessages.has('city')"
                  :error-messages="errorMessages.get('city')"
                  label="City"
                  placeholder="e.g Los Angeles"
                  persistent-placeholder
                  variant="outlined"
                />
              </VCol>
              <VCol cols="6">
                <VTextField
                  v-if="invoiceStateOptions.length === 0"
                  v-model="invoiceFormState"
                  density="compact"
                  color="primary"
                  :disabled="loading"
                  :error="errorMessages.has('state')"
                  :error-messages="errorMessages.get('state')"
                  label="State"
                  placeholder="e.g CA"
                  persistent-placeholder
                  variant="outlined"
                />
                <VAutocomplete
                  v-else
                  v-model="invoiceFormState"
                  density="compact"
                  color="primary"
                  :disabled="loading"
                  :error="errorMessages.has('state')"
                  :error-messages="errorMessages.get('state')"
                  :items="invoiceStateOptions"
                  label="State"
                  placeholder="e.g CA"
                  persistent-placeholder
                  variant="outlined"
                />
              </VCol>
            </VRow>
            <VRow>
              <VCol cols="6">
                <VTextField
                  v-model="invoiceFormZipCode"
                  density="compact"
                  color="primary"
                  :disabled="loading"
                  :error="errorMessages.has('zip_code')"
                  :error-messages="errorMessages.get('zip_code')"
                  label="Zip Code"
                  placeholder="e.g 46001"
                  persistent-placeholder
                  variant="outlined"
                />
              </VCol>
              <VCol cols="6">
                <VAutocomplete
                  v-model="invoiceFormCountry"
                  density="compact"
                  color="primary"
                  :disabled="loading"
                  :error="errorMessages.has('country')"
                  :error-messages="errorMessages.get('country')"
                  :items="countries"
                  label="Country"
                  placeholder="e.g United States"
                  persistent-placeholder
                  variant="outlined"
                />
              </VCol>
            </VRow>
            <VRow>
              <VCol cols="12">
                <VTextarea
                  v-model="invoiceFormNotes"
                  density="compact"
                  color="primary"
                  :disabled="loading"
                  :error="errorMessages.has('notes')"
                  :error-messages="errorMessages.get('notes')"
                  rows="3"
                  label="Notes (optional)"
                  placeholder="e.g Thanks for doing business with us!"
                  persistent-placeholder
                  variant="outlined"
                />
              </VCol>
            </VRow>
          </VContainer>
        </VCardText>
        <VCardActions class="pb-4 mt-n4">
          <VBtn
            variant="flat"
            :loading="loading"
            color="primary"
            @click="generateInvoice"
          >
            <VIcon start :icon="mdiDownloadOutline" />
            Download Invoice
          </VBtn>
          <VSpacer />
          <VBtn
            color="warning"
            variant="text"
            @click="subscriptionInvoiceDialog = false"
          >
            Close
          </VBtn>
        </VCardActions>
      </VCard>
    </VDialog>
  </VContainer>
</template>
