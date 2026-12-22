import { defineStore } from 'pinia'
import type {
  EntitiesBillingUsage,
  EntitiesUser,
  EntitiesWebhook,
  EntitiesDiscord,
  EntitiesMessageSendSchedule,
  EntitiesPhoneAPIKey,
  RequestsWebhookStore,
  RequestsWebhookUpdate,
  RequestsDiscordStore,
  RequestsDiscordUpdate,
  RequestsMessageSendScheduleStore,
  RequestsUserNotificationUpdate,
  RequestsUserPaymentInvoice,
  ResponsesUserSubscriptionPaymentsResponse,
} from '~~/shared/types/api'

export interface StripeBilling {
  enabled: boolean
  portal: boolean
  pending: boolean
  checkout: boolean
  invoices?: boolean
}

// Stripe charge units differ from Intl display precision (https://docs.stripe.com/currencies).
const zeroDecimal = new Set([
  'bif',
  'clp',
  'djf',
  'gnf',
  'jpy',
  'kmf',
  'krw',
  'mga',
  'pyg',
  'rwf',
  'vnd',
  'vuv',
  'xaf',
  'xof',
  'xpf',
])
const threeDecimal = new Set(['bhd', 'jod', 'kwd', 'omr', 'tnd'])

function stripeChargeDigits(currency: string) {
  if (zeroDecimal.has(currency)) return 0
  return threeDecimal.has(currency) ? 3 : 2
}

interface StripeInvoice {
  id: string
  created_at: string
  amount_paid: number
  tax: number
  currency: string
  pdf: string
}

export interface SubscriptionPayment {
  id: string
  attributes: Pick<
    ResponsesUserSubscriptionPaymentsResponse['data'][number]['attributes'],
    | 'created_at'
    | 'status'
    | 'status_formatted'
    | 'tax_formatted'
    | 'total_formatted'
  >
  pdf?: string
}

function stripeURL(
  url: string,
  ...hosts: ('checkout' | 'billing' | 'invoice' | 'pay')[]
) {
  const { origin } = new URL(url)
  if (!hosts.some((host) => origin === `https://${host}.stripe.com`)) {
    throw new Error('Invalid Stripe URL')
  }
  return url
}

export const useBillingStore = defineStore('billing', () => {
  const billingUsage = ref<EntitiesBillingUsage | null>(null)
  const billingUsageHistory = ref<EntitiesBillingUsage[]>([])
  const { apiFetch } = useApi()
  const notificationsStore = useNotificationsStore()

  async function loadBillingUsage(signal?: AbortSignal) {
    try {
      const response = await apiFetch<{ data: EntitiesBillingUsage }>(
        '/v1/billing/usage',
        { signal },
      )
      if (!signal?.aborted) billingUsage.value = response.data
    } catch (error) {
      if (!signal?.aborted) throw error
    }
  }

  async function loadBillingUsageHistory(signal?: AbortSignal) {
    try {
      const response = await apiFetch<{ data: EntitiesBillingUsage[] }>(
        '/v1/billing/usage-history',
        { signal },
      )
      if (!signal?.aborted) billingUsageHistory.value = response.data
    } catch (error) {
      if (!signal?.aborted) throw error
    }
  }

  async function getStripeBilling(
    signal?: AbortSignal,
  ): Promise<StripeBilling> {
    const { data } = await apiFetch<{ data?: StripeBilling | null }>(
      '/stripe/status',
      { signal },
    )
    if (
      typeof data?.enabled !== 'boolean' ||
      typeof data.portal !== 'boolean' ||
      typeof data.pending !== 'boolean' ||
      typeof data.checkout !== 'boolean' ||
      (data.invoices !== undefined && typeof data.invoices !== 'boolean') ||
      (!data.enabled && (data.portal || data.checkout)) ||
      (data.pending && data.checkout)
    ) {
      throw new Error('Invalid Stripe billing status')
    }
    return data
  }

  async function startStripeCheckout(plan: string): Promise<string> {
    const { data } = await apiFetch<{ data: string }>('/stripe/checkout', {
      method: 'POST',
      body: { plan },
    })
    return stripeURL(data, 'checkout')
  }

  async function openStripePortal(): Promise<string> {
    const { data } = await apiFetch<{ data: string }>('/stripe/portal', {
      method: 'POST',
    })
    return stripeURL(data, 'billing')
  }

  async function getStripeInvoices(
    signal?: AbortSignal,
  ): Promise<SubscriptionPayment[]> {
    const { data } = await apiFetch<{ data: StripeInvoice[] }>(
      '/stripe/invoices',
      { signal },
    )
    return data.map(({ id, pdf, created_at, currency, tax, amount_paid }) => {
      const digits = stripeChargeDigits(currency)
      // ISK and UGX are encoded in hundredths but charged in whole units.
      const precision = currency === 'isk' || currency === 'ugx' ? 0 : digits
      const money = new Intl.NumberFormat('en-US', {
        style: 'currency',
        currency,
        minimumFractionDigits: precision,
        maximumFractionDigits: precision,
      })
      const scale = 10 ** digits
      return {
        id,
        pdf: pdf && stripeURL(pdf, 'invoice', 'pay'),
        attributes: {
          created_at,
          status: 'paid',
          status_formatted: 'Paid',
          tax_formatted: money.format(tax / scale),
          total_formatted: money.format(amount_paid / scale),
        },
      }
    })
  }

  async function getSubscriptionUpdateLink(): Promise<string> {
    const response = await apiFetch<{ data: string }>(
      '/v1/users/subscription-update-url',
    )
    const url = new URL(response.data)
    if (
      url.protocol !== 'https:' ||
      !(
        url.host === 'lemonsqueezy.com' ||
        url.host.endsWith('.lemonsqueezy.com')
      )
    ) {
      throw new Error('Invalid Lemon Squeezy portal URL')
    }
    return url.href
  }

  async function cancelSubscription(): Promise<void> {
    await apiFetch('/v1/users/subscription', {
      method: 'DELETE',
    })
  }

  async function indexSubscriptionPayments(): Promise<ResponsesUserSubscriptionPaymentsResponse> {
    const response = await apiFetch<ResponsesUserSubscriptionPaymentsResponse>(
      '/v1/users/subscription/payments',
      { params: { limit: 100 } },
    )
    return response
  }

  async function generateSubscriptionPaymentInvoice(
    subscriptionInvoiceId: string,
    request: RequestsUserPaymentInvoice,
  ): Promise<void> {
    const response = await apiFetch(
      `/v1/users/subscription/invoices/${subscriptionInvoiceId}`,
      {
        method: 'POST',
        body: request,
        responseType: 'blob',
      },
    )

    const pdfBlob = new Blob([response as Blob], { type: 'application/pdf' })
    const url = window.URL.createObjectURL(pdfBlob)
    const tempLink = document.createElement('a')
    tempLink.href = url
    tempLink.setAttribute('download', 'Invoice.pdf')
    document.body.appendChild(tempLink)
    tempLink.click()
    document.body.removeChild(tempLink)
    window.URL.revokeObjectURL(url)
  }

  // Webhooks
  async function createWebhook(
    payload: RequestsWebhookStore,
  ): Promise<EntitiesWebhook> {
    const response = await apiFetch<{ data: EntitiesWebhook }>('/v1/webhooks', {
      method: 'POST',
      body: payload,
    })
    return response.data
  }

  async function getWebhooks(): Promise<EntitiesWebhook[]> {
    const response = await apiFetch<{ data: EntitiesWebhook[] }>(
      '/v1/webhooks',
      {
        params: { limit: 100 },
      },
    )
    return response.data
  }

  async function updateWebhook(
    payload: RequestsWebhookUpdate & { id: string },
  ): Promise<EntitiesWebhook> {
    const response = await apiFetch<{ data: EntitiesWebhook }>(
      `/v1/webhooks/${payload.id}`,
      {
        method: 'PUT',
        body: payload,
      },
    )
    return response.data
  }

  async function deleteWebhook(id: string): Promise<void> {
    await apiFetch(`/v1/webhooks/${id}`, { method: 'DELETE' })
  }

  // Discord
  async function createDiscord(
    payload: RequestsDiscordStore,
  ): Promise<EntitiesDiscord> {
    const response = await apiFetch<{ data: EntitiesDiscord }>(
      '/v1/discord-integrations',
      {
        method: 'POST',
        body: payload,
      },
    )
    return response.data
  }

  async function getDiscordIntegrations(): Promise<EntitiesDiscord[]> {
    const response = await apiFetch<{ data: EntitiesDiscord[] }>(
      '/v1/discord-integrations',
      {
        params: { limit: 100 },
      },
    )
    return response.data
  }

  async function updateDiscordIntegration(
    payload: RequestsDiscordUpdate & { id: string },
  ): Promise<EntitiesDiscord> {
    const response = await apiFetch<{ data: EntitiesDiscord }>(
      `/v1/discord-integrations/${payload.id}`,
      {
        method: 'PUT',
        body: payload,
      },
    )
    return response.data
  }

  async function deleteDiscordIntegration(id: string): Promise<void> {
    await apiFetch(`/v1/discord-integrations/${id}`, { method: 'DELETE' })
  }

  // Send Schedules
  async function getSendSchedules(): Promise<EntitiesMessageSendSchedule[]> {
    const response = await apiFetch<{ data: EntitiesMessageSendSchedule[] }>(
      '/v1/send-schedules',
    )
    return response.data
  }

  async function createSendSchedule(
    payload: RequestsMessageSendScheduleStore,
  ): Promise<EntitiesMessageSendSchedule> {
    const response = await apiFetch<{ data: EntitiesMessageSendSchedule }>(
      '/v1/send-schedules',
      {
        method: 'POST',
        body: payload,
      },
    )
    return response.data
  }

  async function updateSendSchedule(
    payload: RequestsMessageSendScheduleStore & { id: string },
  ): Promise<EntitiesMessageSendSchedule> {
    const response = await apiFetch<{ data: EntitiesMessageSendSchedule }>(
      `/v1/send-schedules/${payload.id}`,
      {
        method: 'PUT',
        body: payload,
      },
    )
    return response.data
  }

  async function deleteSendSchedule(id: string): Promise<void> {
    await apiFetch(`/v1/send-schedules/${id}`, { method: 'DELETE' })
  }

  // Phone API Keys
  async function storePhoneApiKey(name: string): Promise<EntitiesPhoneAPIKey> {
    const response = await apiFetch<{
      data: EntitiesPhoneAPIKey
      message: string
    }>('/v1/phone-api-keys', {
      method: 'POST',
      body: { name },
    })
    notificationsStore.addNotification({
      message: response.message,
      type: 'success',
    })
    return response.data
  }

  async function indexPhoneApiKeys(): Promise<EntitiesPhoneAPIKey[]> {
    const response = await apiFetch<{ data: EntitiesPhoneAPIKey[] }>(
      '/v1/phone-api-keys',
      {
        params: { limit: 100 },
      },
    )
    return response.data
  }

  async function deletePhoneApiKey(id: string): Promise<void> {
    const response = await apiFetch<{ message: string }>(
      `/v1/phone-api-keys/${id}`,
      { method: 'DELETE' },
    )
    notificationsStore.addNotification({
      message: response.message,
      type: 'success',
    })
  }

  async function deletePhoneFromPhoneApiKey(
    phoneApiKeyId: string,
    phoneId: string,
  ): Promise<void> {
    const response = await apiFetch<{ message: string }>(
      `/v1/phone-api-keys/${phoneApiKeyId}/phones/${phoneId}`,
      { method: 'DELETE' },
    )
    notificationsStore.addNotification({
      message: response.message,
      type: 'success',
    })
  }

  // Email notifications
  async function saveEmailNotifications(
    userId: string,
    payload: RequestsUserNotificationUpdate,
  ): Promise<void> {
    const authStore = useAuthStore()
    const response = await apiFetch<{ data: EntitiesUser }>(
      `/v1/users/${userId}/notifications`,
      {
        method: 'PUT',
        body: payload,
      },
    )
    authStore.user = response.data
  }

  return {
    billingUsage,
    billingUsageHistory,
    loadBillingUsage,
    loadBillingUsageHistory,
    getStripeBilling,
    startStripeCheckout,
    openStripePortal,
    getStripeInvoices,
    getSubscriptionUpdateLink,
    cancelSubscription,
    indexSubscriptionPayments,
    generateSubscriptionPaymentInvoice,
    createWebhook,
    getWebhooks,
    updateWebhook,
    deleteWebhook,
    createDiscord,
    getDiscordIntegrations,
    updateDiscordIntegration,
    deleteDiscordIntegration,
    getSendSchedules,
    createSendSchedule,
    updateSendSchedule,
    deleteSendSchedule,
    storePhoneApiKey,
    indexPhoneApiKeys,
    deletePhoneApiKey,
    deletePhoneFromPhoneApiKey,
    saveEmailNotifications,
  }
})
