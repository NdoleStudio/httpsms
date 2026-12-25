<script setup lang="ts">
import { useOAuthConsent } from '~/composables/useOAuthConsent'

definePageMeta({
  middleware: ['guest'],
  layout: 'blank',
  key: (route) => route.fullPath,
})

useSeoMeta({
  title: 'Log in to your account - httpSMS',
  description:
    'Log in to httpSMS to send and receive SMS messages through your own Android phone with a simple HTTP API.',
})

const route = useRoute()
const to = computed(() => (route.query.to as string) || '/threads')
const isConsent = to.value === '/oauth/consent'
const { details, error, pending, decide } = useOAuthConsent(isConsent)
</script>

<template>
  <VContainer fluid class="fill-height d-flex align-center justify-center">
    <VRow align="center" justify="center">
      <VCol cols="12" md="4" xl="3" class="mt-n16">
        <div class="text-center mb-5">
          <VAvatar color="#121212" size="45" rounded="0" class="mt-n8 mr-4">
            <VImg :src="'/img/logo.svg'" />
          </VAvatar>
          <span class="text-display-small">Welcome</span>
        </div>
        <p
          v-if="isConsent"
          class="text-body-large text-center text-medium-emphasis mt-1 mb-4 text-break"
        >
          <template v-if="details">
            Sign in to review access for <bdi>{{ details.client_name }}</bdi>.
            Signing in does not grant access.
          </template>
          <VProgressLinear
            v-else-if="!error"
            indeterminate
            aria-label="Loading request"
          />
        </p>
        <p
          v-else
          class="text-body-large text-center text-medium-emphasis mt-1 mb-4"
        >
          Join <b>23,273+</b> users who send/receive more than
          <br />
          <b>500,000</b> messages per month
        </p>
        <VAlert v-if="error" type="error" variant="tonal" role="alert">{{
          error
        }}</VAlert>
        <VCard
          v-if="!isConsent || details"
          max-width="500"
          class="mx-auto pa-4"
        >
          <VCardText class="px-4 pt-2 pb-0">
            <ClientOnly>
              <FirebaseAuth :to="to" />
            </ClientOnly>
          </VCardText>
        </VCard>
        <div class="text-center mt-4">
          <template v-if="details">
            <p class="text-body-medium text-medium-emphasis mb-2 text-break">
              Return to
              <bdi dir="ltr">
                <code>{{ details.redirect_uri }}</code>
              </bdi>
            </p>
            <VBtn
              color="error"
              variant="text"
              :loading="!!pending"
              @click="decide('deny')"
            >
              Deny
            </VBtn>
          </template>
          <BackButton v-else-if="!isConsent" />
        </div>
      </VCol>
    </VRow>
  </VContainer>
</template>
