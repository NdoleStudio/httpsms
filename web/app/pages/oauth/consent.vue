<script setup lang="ts">
definePageMeta({
  middleware: ['auth'],
  layout: 'blank',
  key: (route) => route.fullPath,
})

useSeoMeta({
  title: 'Review access - httpSMS',
  robots: 'noindex, nofollow',
  referrer: 'no-referrer',
})

const { account, details, selected, pending, error, decide } = useOAuthConsent()
</script>

<template>
  <VContainer fluid class="fill-height d-flex align-center justify-center">
    <div class="consent-panel my-4">
      <h1 class="text-headline-medium text-sm-display-small text-center mb-5">
        <VAvatar color="#121212" size="45" rounded="0" class="mr-2">
          <VImg src="/img/logo.svg" alt="httpSMS" />
        </VAvatar>
        Review access
      </h1>
      <VCard class="pa-4 pa-sm-6">
        <template v-if="details">
          <p class="text-title-large mt-0 mb-2">
            <bdi>{{ details.client_name }}</bdi> wants access to your httpSMS
            account
          </p>
          <p class="text-body-medium text-medium-emphasis mb-4">
            Signed in as
            {{ account?.email || account?.displayName || account?.id }}
          </p>
          <VDivider />
          <fieldset class="my-4 pa-0 border-0" :disabled="!!pending">
            <legend class="text-title-medium mb-2">Choose what to allow</legend>
            <VCheckbox
              v-for="scope in details.scopes"
              :key="scope.value"
              v-model="selected"
              :label="scope.description"
              :value="scope.value"
              class="my-1"
              density="compact"
              hide-details
              color="primary"
            />
          </fieldset>
          <VDivider />
          <p class="text-body-medium text-medium-emphasis mt-4">
            Only allow access if you recognize this app and its return address:
          </p>
          <bdi class="d-block text-body-medium mt-1" dir="ltr">{{
            details.redirect_uri
          }}</bdi>
        </template>
        <VProgressLinear
          v-else-if="!error"
          indeterminate
          aria-label="Loading request"
        />
        <VAlert
          v-if="error"
          type="error"
          variant="tonal"
          role="alert"
          :class="{ 'mt-4': details }"
        >
          {{ error }}
        </VAlert>
        <div v-if="details" class="d-flex ga-4 mt-6">
          <VBtn
            class="flex-1-1-0"
            color="error"
            variant="text"
            :disabled="!!pending"
            :loading="pending === 'deny'"
            @click="decide('deny')"
          >
            Deny
          </VBtn>
          <VBtn
            class="flex-1-1-0"
            color="primary"
            :disabled="!!pending || !selected.length"
            :loading="pending === 'allow'"
            @click="decide('allow')"
          >
            Allow
          </VBtn>
        </div>
      </VCard>
    </div>
  </VContainer>
</template>

<style scoped>
.consent-panel {
  width: min(100%, 460px);
  overflow-wrap: anywhere;
}
</style>
