import { defineStore } from 'pinia'
import type { User as FirebaseUser } from 'firebase/auth'
import { setAuthHeader, setApiKey } from '../composables/useApi'
import type { EntitiesUser } from '~~/shared/types/api'

export interface AuthUser {
  email: string | null
  displayName: string | null
  id: string
}

export const useAuthStore = defineStore('auth', () => {
  const authStateChanged = ref(false)
  const authUser = ref<AuthUser | null>(null)
  const user = ref<EntitiesUser | null>(null)
  const { apiFetch } = useApi()
  let sessionVersion = 0
  let userRequest = 0
  let lastLoaded = 0
  let profileVersion = 0
  let keyVersion = 0
  let rotation: { userId: string; pending: Promise<EntitiesUser> } | undefined

  function clearCredentials() {
    sessionVersion++
    rotation = undefined
    user.value = null
    setAuthHeader(null)
    setApiKey(null)
  }

  async function setAuthUserAction(newUser: AuthUser | null | undefined) {
    const userChanged = newUser?.id !== authUser.value?.id
    if (userChanged) clearCredentials()
    authUser.value = newUser ?? null
    authStateChanged.value = true

    if (userChanged && newUser) {
      await Promise.all([loadUser(), loadPhones()])
    }
  }

  async function onAuthStateChanged(firebaseUser: FirebaseUser | null) {
    if (firebaseUser == null) {
      resetState()
      return
    }
    if (authUser.value?.id !== firebaseUser.uid) clearCredentials()
    const session = sessionVersion
    const token = await firebaseUser.getIdToken()
    if (session !== sessionVersion) return
    setAuthHeader(token)
    const { uid, email, displayName } = firebaseUser
    authUser.value = { id: uid, email, displayName }
    authStateChanged.value = true
  }

  async function onIdTokenChanged(firebaseUser: FirebaseUser | null) {
    await onAuthStateChanged(firebaseUser)
  }

  async function loadUser(signal?: AbortSignal) {
    const session = sessionVersion
    const request = ++userRequest
    const profile = profileVersion
    const key = keyVersion
    const response = await apiFetch<{ data: EntitiesUser }>('/v1/users/me', {
      signal,
    })
    if (signal?.aborted) return
    if (session !== sessionVersion || request < lastLoaded) return
    lastLoaded = request
    // A concurrent mutation owns only its fields, not the subscription snapshot.
    const account = { ...response.data }
    if (user.value && profile !== profileVersion) {
      account.timezone = user.value.timezone
      account.active_phone_id = user.value.active_phone_id
    }
    if (user.value && key !== keyVersion) account.api_key = user.value.api_key
    applyAccount(account)
  }

  async function updateUser(payload: { owner?: string; timezone?: string }) {
    const session = sessionVersion
    const phonesStore = usePhonesStore()
    if (payload.owner) {
      phonesStore.setOwner(payload.owner)
    }

    const activePhone = phonesStore.activePhone
    if (!activePhone) return

    const request = ++userRequest
    const loaded = lastLoaded
    const key = keyVersion
    const response = await apiFetch<{ data: EntitiesUser }>('/v1/users/me', {
      method: 'PUT',
      body: {
        active_phone_id: activePhone.id,
        timezone: payload.timezone ?? user.value?.timezone,
      },
    })

    if (session !== sessionVersion || request < profileVersion) return
    profileVersion = request
    if (user.value && (loaded !== lastLoaded || key !== keyVersion)) {
      user.value.timezone = response.data.timezone
      user.value.active_phone_id = response.data.active_phone_id
    } else {
      applyAccount(response.data)
    }
  }

  async function deleteUserAccount(): Promise<string> {
    await apiFetch<{ message: string }>('/v1/users/me', {
      method: 'DELETE',
    })
    return 'Your account has been deleted successfully'
  }

  async function rotateApiKey(userId: string): Promise<EntitiesUser> {
    if (rotation?.userId === userId) return rotation.pending
    const pending = requestKeyRotation(userId)
    rotation = { userId, pending }
    try {
      return await pending
    } finally {
      if (rotation?.pending === pending) rotation = undefined
    }
  }

  async function requestKeyRotation(userId: string): Promise<EntitiesUser> {
    const session = sessionVersion
    const request = ++userRequest
    const loaded = lastLoaded
    const profile = profileVersion
    const response = await apiFetch<{ data: EntitiesUser }>(
      `/v1/users/${userId}/api-keys`,
      {
        method: 'DELETE',
      },
    )
    if (session !== sessionVersion || request < keyVersion) return response.data
    keyVersion = request
    if (user.value && (loaded !== lastLoaded || profile !== profileVersion)) {
      applyAccount({ ...user.value, api_key: response.data.api_key })
    } else {
      applyAccount(response.data)
    }
    return response.data
  }

  function applyAccount(account: EntitiesUser) {
    setApiKey(account.api_key)
    user.value = account
  }

  function resetState() {
    clearCredentials()
    authUser.value = null
    authStateChanged.value = true
  }

  function loadPhones() {
    const phonesStore = usePhonesStore()
    return phonesStore.loadPhones(false)
  }

  return {
    authStateChanged,
    authUser,
    user,
    setAuthUserAction,
    onAuthStateChanged,
    onIdTokenChanged,
    loadUser,
    updateUser,
    deleteUserAccount,
    rotateApiKey,
    resetState,
  }
})
