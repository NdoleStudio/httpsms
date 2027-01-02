package com.httpsms

import android.content.Context
import com.google.android.gms.tasks.Tasks
import com.google.firebase.messaging.FirebaseMessaging
import java.net.URI
import java.util.UUID
import java.util.concurrent.TimeUnit

internal fun firebaseToken(): String? = runCatching {
    Tasks.await(FirebaseMessaging.getInstance().token, 30, TimeUnit.SECONDS)
}.getOrNull()?.takeIf { it.isNotBlank() }

internal class CloudConfig(
    val key: String,
    val server: URI,
    val numbers: Map<Int, String>,
    val subscriptions: Map<Int, Int>
) {
    fun valid(context: Context) = AccessPolicy.validKey(key) && server.scheme.equals("https", true) &&
        (server.port == -1 || server.port in 1..65535) &&
        !server.host.isNullOrBlank() && server.userInfo == null && server.query == null && server.fragment == null &&
        numbers.keys == subscriptions.keys && numbers.values.none { it.isBlank() } &&
        numbers.values.distinct().size == numbers.size &&
        SmsAccess.gatewayAllowed(context) && AccessPolicy.matches(subscriptions, SmsAccess.subscriptions(context))
}

/** Login attempts and logout share the [CloudSession] lock; network calls must not hold it. */
internal object CloudRegistration {
    private var registration: String? = null

    fun beginLogin(): String = synchronized(CloudSession) {
        UUID.randomUUID().toString().also { registration = it }
    }

    fun cancelLogin(ticket: String?) = synchronized(CloudSession) {
        if (ticket == registration) registration = null
    }

    fun invalidate() = synchronized(CloudSession) { registration = null }

    enum class LoginResult { CONNECTED, REJECTED, RETRY, INVALID }

    internal fun login(
        context: Context,
        ticket: String,
        config: CloudConfig,
        confirmedSubscriptions: Map<Int, Int>?
    ): LoginResult {
        val legacy = legacyDirect(context)
        fun permitted() = synchronized(CloudSession) {
            ticket == registration && !CloudSession.connected(context) && config.valid(context) &&
                (!legacy || legacyDirect(context) && AccessPolicy.confirmed(confirmedSubscriptions, config.subscriptions))
        }
        if (!permitted()) return LoginResult.INVALID
        val token = firebaseToken() ?: return LoginResult.RETRY
        val api = HttpSmsApiService.registration(config, ::permitted)
        val users = mutableListOf<String?>()
        for ((slot, number) in config.numbers.toSortedMap()) {
            if (!permitted()) return LoginResult.INVALID
            val (phone, rejected, _) = api.updateFcmToken(number, gatewaySims[slot], token)
            if (rejected != null) return LoginResult.REJECTED
            if (phone == null) return LoginResult.RETRY
            users.add(phone.userID)
        }
        synchronized(CloudSession) {
            if (!permitted()) return LoginResult.INVALID
            if (!AccessPolicy.verified(users, config.numbers.size)) return LoginResult.REJECTED
            val owner = users.first()!!
            val previous = Settings.getUserID(context)
            val keepSettings = legacy && config.key == Settings.getApiKeyOrDefault(context) &&
                config.server == Settings.getServerUrlOrDefault(context)
            if (keepSettings && previous.isNotBlank() && previous != owner) return LoginResult.REJECTED
            if (!keepSettings) Settings.clearCloud(context, reconnect = false)
            CloudTasks.discardOldWork(context)
            Settings.saveCloud(context, config, owner, token, SessionStamp())
            invalidate()
            return LoginResult.CONNECTED
        }
    }

    internal fun legacyDirect(context: Context) = AccessPolicy.legacyDirect(
        BuildConfig.FLAVOR, Settings.distribution(context), Settings.getApiKeyOrDefault(context),
        Settings.getSIM1PhoneNumber(context)
    )
}
