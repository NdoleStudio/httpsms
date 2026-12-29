package com.httpsms

import android.app.Activity
import android.content.Context
import android.content.Intent
import androidx.work.Constraints
import androidx.work.ExistingPeriodicWorkPolicy
import androidx.work.NetworkType
import androidx.work.PeriodicWorkRequestBuilder
import androidx.work.WorkManager
import androidx.work.workDataOf
import com.google.android.gms.tasks.Tasks
import com.google.firebase.messaging.FirebaseMessaging
import com.httpsms.services.StickyNotificationService
import com.httpsms.worker.HeartbeatWorker
import java.net.URI
import java.util.UUID
import java.util.concurrent.TimeUnit

internal class SessionStamp(
    val id: String = UUID.randomUUID().toString(),
    val startedAt: Long = System.currentTimeMillis()
) {
    fun acceptsRefresh(current: String?, owner: String, users: List<String?>) =
        AccessPolicy.sameSession(id, current) && owner.isNotBlank() &&
            users.isNotEmpty() && users.all { it == owner }
}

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

object CloudSession {
    const val KEY = "cloud.session"
    const val TAG = "cloud.work"
    private const val LEGACY_HEARTBEAT = "TAG_HEARTBEAT_WORKER"
    private val network = Constraints.Builder().setRequiredNetworkType(NetworkType.CONNECTED).build()
    private val sims = listOf(Constants.SIM1, Constants.SIM2)
    private var registration: String? = null

    fun open(context: Context) {
        val target = if (connected(context)) MainActivity::class.java else LoginActivity::class.java
        context.startActivity(Intent(context, target).apply {
            if (context !is Activity) addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
        })
    }

    fun connected(context: Context) = Settings.session(context) != null

    @Synchronized
    fun id(context: Context): String? {
        val stamp = Settings.session(context) ?: return null
        if (!SmsAccess.gatewayAllowed(context)) return null
        val current = SmsAccess.subscriptions(context) ?: return null
        val registered = Settings.registered(context)
        if (AccessPolicy.changed(registered, current)) {
            disconnect(context, reconnect = true)
            return null
        }
        return stamp.id.takeIf { AccessPolicy.matches(registered, current) }
    }

    fun accepts(context: Context, id: String?): Boolean = AccessPolicy.sameSession(id, id(context))

    fun startedAt(context: Context): Long = Settings.session(context)?.startedAt ?: Long.MAX_VALUE

    @Synchronized
    fun subscription(context: Context, sim: String): Int? {
        id(context) ?: return null
        return Settings.registered(context)[sims.indexOf(sim)]
    }

    fun enabled(context: Context) = sims.any { Settings.getActiveStatus(context, it) }

    @Synchronized
    internal fun beginLogin(): String = UUID.randomUUID().toString().also { registration = it }

    @Synchronized
    internal fun cancelLogin(ticket: String?) {
        if (ticket == registration) registration = null
    }

    private fun firebaseToken(): String? = runCatching {
        Tasks.await(FirebaseMessaging.getInstance().token, 30, TimeUnit.SECONDS)
    }.getOrNull()?.takeIf { it.isNotBlank() }

    internal enum class LoginResult { CONNECTED, REJECTED, RETRY, INVALID }

    internal fun login(
        context: Context,
        ticket: String,
        config: CloudConfig,
        confirmedSubscriptions: Map<Int, Int>?
    ): LoginResult {
        val legacy = legacyDirect(context)
        fun permitted() = synchronized(this) {
            ticket == registration && !connected(context) && config.valid(context) &&
                (!legacy || legacyDirect(context) && AccessPolicy.confirmed(confirmedSubscriptions, config.subscriptions))
        }
        if (!permitted()) return LoginResult.INVALID
        val token = firebaseToken() ?: return LoginResult.RETRY
        val api = HttpSmsApiService.registration(config, ::permitted)
        val users = mutableListOf<String?>()
        for ((slot, number) in config.numbers.toSortedMap()) {
            if (!permitted()) return LoginResult.INVALID
            val (phone, rejected, _) = api.updateFcmToken(number, sims[slot], token)
            if (rejected != null) return LoginResult.REJECTED
            if (phone == null) return LoginResult.RETRY
            users.add(phone.userID)
        }
        synchronized(this) {
            if (!permitted()) return LoginResult.INVALID
            if (!AccessPolicy.verified(users, config.numbers.size)) return LoginResult.REJECTED
            val owner = users.first()!!
            val previous = Settings.getUserID(context)
            val keepSettings = legacy && config.key == Settings.getApiKeyOrDefault(context) &&
                config.server == Settings.getServerUrlOrDefault(context)
            if (keepSettings && previous.isNotBlank() && previous != owner) return LoginResult.REJECTED
            if (!keepSettings) Settings.clearCloud(context, reconnect = false)
            discardOldWork(context)
            Settings.saveCloud(context, config, owner, token, SessionStamp())
            registration = null
            return LoginResult.CONNECTED
        }
    }

    internal fun legacyDirect(context: Context) = AccessPolicy.legacyDirect(
        BuildConfig.FLAVOR, Settings.distribution(context), Settings.getApiKeyOrDefault(context),
        Settings.getSIM1PhoneNumber(context)
    )

    fun refresh(context: Context, session: String, token: String? = null) {
        if (!accepts(context, session) || !enabled(context)) return
        if (token == null && System.currentTimeMillis() - Settings.getFcmTokenLastUpdateTimestamp(context) <
            TimeUnit.DAYS.toMillis(1)) return
        val app = context.applicationContext
        Thread {
            if (!accepts(app, session)) return@Thread
            val currentToken = token ?: firebaseToken() ?: return@Thread
            val api = HttpSmsApiService.create(app, session)
            val users = mutableListOf<String?>()
            for (sim in sims) {
                if (!accepts(app, session)) return@Thread
                if (!Settings.getActiveStatus(app, sim)) continue
                val phone = api.updateFcmToken(Settings.getPhoneNumber(app, sim), sim, currentToken).first
                    ?: return@Thread
                users.add(phone.userID)
            }
            synchronized(this) {
                if (!accepts(app, session)) return@Thread
                val stamp = Settings.session(app) ?: return@Thread
                if (stamp.acceptsRefresh(session, Settings.getUserID(app), users)) {
                    Settings.saveToken(app, currentToken)
                } else {
                    reject(app, session)
                }
            }
        }.start()
    }

    fun heartbeat(context: Context, id: String?): Boolean {
        if (!accepts(context, id)) return false
        val numbers = sims.filter { Settings.getActiveStatus(context, it) }
            .map { Settings.getPhoneNumber(context, it) }
        if (numbers.isEmpty()) return false
        val sent = runCatching {
            HttpSmsApiService.create(context, id).storeHeartbeat(numbers.toTypedArray(), Settings.isCharging(context))
        }.getOrDefault(false)
        synchronized(this) {
            if (!sent || !accepts(context, id)) return false
            Settings.setHeartbeatTimestampAsync(context, System.currentTimeMillis())
            return true
        }
    }

    @Synchronized
    fun resume(context: Context) {
        val work = WorkManager.getInstance(context)
        if (!connected(context) && Settings.getApiKeyOrDefault(context).isNotBlank()) {
            // Old direct installs stored numbers but no trusted subscription IDs.
            if (legacyDirect(context)) discardOldWork(context) else disconnect(context, reconnect = true)
            return
        }
        val generation = id(context)
        val service = Intent(context, StickyNotificationService::class.java)
        if (generation == null || !enabled(context)) {
            context.stopService(service)
            return
        }
        val heartbeat = PeriodicWorkRequestBuilder<HeartbeatWorker>(15, TimeUnit.MINUTES)
            .setInputData(workDataOf(KEY to generation)).setConstraints(network).addTag(TAG).build()
        work.enqueueUniquePeriodicWork("cloud.heartbeat.$generation", ExistingPeriodicWorkPolicy.KEEP, heartbeat)
        runCatching { context.startForegroundService(service.putExtra(KEY, generation)) }
        refresh(context, generation)
    }

    @Synchronized
    fun roleChanged(context: Context) {
        if (SmsAccess.play) {
            if (!SmsAccess.isDefault(context)) registration = null
            settingsChanged(context)
        } else {
            resume(context)
        }
    }

    @Synchronized
    fun settingsChanged(context: Context) {
        if (!connected(context)) return
        Settings.rotateSession(context, SessionStamp())
        WorkManager.getInstance(context).cancelAllWorkByTag(TAG)
        discardOldWork(context)
        resume(context)
    }

    private fun discardOldWork(context: Context) {
        ForwardWorker.discardObservers(context)
        val work = WorkManager.getInstance(context)
        work.cancelUniqueWork(LEGACY_HEARTBEAT)
        work.cancelAllWorkByTag(Constants.TAG_PENDING_MMS_WORK)
        Settings.clearPendingMmsRecords(context)
    }

    @Synchronized
    internal fun reject(context: Context, generation: String?) {
        if (AccessPolicy.sameSession(generation, Settings.session(context)?.id)) {
            disconnect(context, reconnect = true)
        }
    }

    @Synchronized
    fun logout(context: Context) = disconnect(context, reconnect = false)

    private fun disconnect(context: Context, reconnect: Boolean) {
        registration = null
        Settings.clearCloud(context, reconnect)
        context.stopService(Intent(context, StickyNotificationService::class.java))
        WorkManager.getInstance(context).cancelAllWorkByTag(TAG)
        discardOldWork(context)
    }
}
