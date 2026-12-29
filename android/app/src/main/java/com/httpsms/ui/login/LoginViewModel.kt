package com.httpsms.ui.login

import android.content.Context
import android.telephony.SubscriptionManager
import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.httpsms.AccessPolicy
import com.httpsms.CloudConfig
import com.httpsms.CloudRegistration
import com.httpsms.Settings
import com.httpsms.SmsAccess
import com.httpsms.validators.PhoneNumberValidator
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.net.URI

data class LoginUiState(
    val apiKey: String = "",
    val phoneNumberSIM1: String = "",
    val phoneNumberSIM2: String = "",
    val serverUrl: String = "",
    val isLoading: Boolean = false,
    val apiKeyError: String? = null,
    val phoneNumberSIM1Error: String? = null,
    val phoneNumberSIM2Error: String? = null,
    val serverUrlError: String? = null,
    val subscriptions: Map<Int, Int> = emptyMap(),
    val legacyDirect: Boolean = false,
    val confirmedSubscriptions: Map<Int, Int>? = null,
    val reconnect: Boolean = false,
    val loginSuccess: Boolean = false
)

class LoginViewModel : ViewModel() {
    private val state = MutableStateFlow(LoginUiState())
    val uiState = state.asStateFlow()
    private var ticket: String? = null

    internal fun initialize(context: Context) {
        if (state.value.serverUrl.isNotEmpty()) return
        state.value = LoginUiState(
            serverUrl = Settings.getServerUrlOrDefault(context).toString(),
            phoneNumberSIM1 = Settings.getSIM1PhoneNumber(context),
            phoneNumberSIM2 = Settings.getSIM2PhoneNumber(context),
            legacyDirect = CloudRegistration.legacyDirect(context),
            reconnect = Settings.reconnectRequired(context)
        )
    }

    @Suppress("DEPRECATION")
    internal fun detect(context: Context): Boolean {
        val active = if (SmsAccess.gatewayAllowed(context)) SmsAccess.subscriptions(context) else null
        val before = state.value
        if (active.orEmpty() == before.subscriptions) return false
        val numbers = if (active == null) emptyMap() else try {
            context.getSystemService(SubscriptionManager::class.java)?.activeSubscriptionInfoList
                ?.associate { it.subscriptionId to it.number.orEmpty() }.orEmpty()
        } catch (_: SecurityException) {
            emptyMap()
        }
        fun number(slot: Int, old: String) = when {
            active?.get(slot) == null -> ""
            before.subscriptions[slot] == active[slot] -> old
            before.subscriptions.isEmpty() && old.isNotBlank() -> old
            else -> numbers[active[slot]].orEmpty()
        }
        state.value = before.copy(
            subscriptions = active.orEmpty(),
            confirmedSubscriptions = null,
            phoneNumberSIM1 = number(0, before.phoneNumberSIM1),
            phoneNumberSIM2 = number(1, before.phoneNumberSIM2)
        )
        return true
    }

    fun onApiKeyChange(value: String) {
        state.value = state.value.copy(apiKey = value, apiKeyError = null)
    }

    fun onPhoneNumberSIM1Change(value: String) {
        state.value = state.value.copy(phoneNumberSIM1 = value, phoneNumberSIM1Error = null, confirmedSubscriptions = null)
    }

    fun onPhoneNumberSIM2Change(value: String) {
        state.value = state.value.copy(phoneNumberSIM2 = value, phoneNumberSIM2Error = null, confirmedSubscriptions = null)
    }

    internal fun confirmSubscriptions(confirmed: Boolean) {
        state.value = state.value.copy(confirmedSubscriptions = if (confirmed) state.value.subscriptions else null)
    }

    fun onServerUrlChange(value: String) {
        state.value = state.value.copy(serverUrl = value, serverUrlError = null)
    }

    internal fun login(context: Context, countryCode: String) {
        val form = state.value
        if (form.isLoading) return
        val server = runCatching { URI(form.serverUrl.trim()) }.getOrNull()
        val key = if (form.legacyDirect && form.apiKey.isEmpty() && server == Settings.getServerUrlOrDefault(context)) {
            Settings.getApiKeyOrDefault(context)
        } else form.apiKey
        val invalidNumber = "Enter a valid international phone number"
        val numbers = mapOf(0 to form.phoneNumberSIM1.trim(), 1 to form.phoneNumberSIM2.trim())
            .filterKeys { it in form.subscriptions }
        fun invalid(slot: Int) = slot in numbers && !PhoneNumberValidator.isValidPhoneNumber(numbers.getValue(slot), countryCode)
        when {
            numbers.isEmpty() -> state.value = form.copy(serverUrlError = "An active SIM is required.")
            form.legacyDirect && !AccessPolicy.confirmed(form.confirmedSubscriptions, form.subscriptions) ->
                state.value = form.copy(serverUrlError = "Confirm your current SIM numbers to continue.")
            !AccessPolicy.validKey(key) -> state.value = form.copy(apiKeyError = "Enter a valid API key without spaces or line breaks.")
            invalid(0) -> state.value = form.copy(phoneNumberSIM1Error = invalidNumber)
            invalid(1) -> state.value = form.copy(phoneNumberSIM2Error = invalidNumber)
            server == null || !server.scheme.equals("https", true) || server.host.isNullOrBlank() ->
                state.value = form.copy(serverUrlError = "Enter an HTTPS server URL.")
            else -> {
                val config = CloudConfig(key, server,
                    numbers.mapValues { PhoneNumberValidator.formatE164(it.value, countryCode) }, form.subscriptions)
                state.value = form.copy(isLoading = true, apiKeyError = null, serverUrlError = null)
                val attempt = CloudRegistration.beginLogin()
                ticket = attempt
                viewModelScope.launch {
                    val result = withContext(Dispatchers.IO) {
                        CloudRegistration.login(context, attempt, config, form.confirmedSubscriptions)
                    }
                    CloudRegistration.cancelLogin(attempt)
                    state.value = state.value.copy(
                        isLoading = false,
                        loginSuccess = result == CloudRegistration.LoginResult.CONNECTED,
                        serverUrlError = when (result) {
                            CloudRegistration.LoginResult.CONNECTED -> null
                            CloudRegistration.LoginResult.REJECTED -> "Registration rejected. Check your API key and numbers."
                            CloudRegistration.LoginResult.RETRY -> "Can't connect. Check your network, server and Google Play Services."
                            CloudRegistration.LoginResult.INVALID -> "Check the server, SIM numbers and permissions, then try again."
                        }
                    )
                }
            }
        }
    }

    override fun onCleared() {
        CloudRegistration.cancelLogin(ticket)
    }
}
