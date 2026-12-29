package com.httpsms

import android.content.Context
import android.content.Intent
import androidx.work.Constraints
import androidx.work.ExistingPeriodicWorkPolicy
import androidx.work.NetworkType
import androidx.work.PeriodicWorkRequestBuilder
import androidx.work.WorkManager
import androidx.work.workDataOf
import com.httpsms.services.StickyNotificationService
import com.httpsms.worker.HeartbeatWorker
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit

internal object CloudTasks {
    private const val LEGACY_HEARTBEAT = "TAG_HEARTBEAT_WORKER"
    private val network = Constraints.Builder().setRequiredNetworkType(NetworkType.CONNECTED).build()
    // The server uses the last registration it receives. Serialize the entire upload, not just saveToken.
    private val registrations = Executors.newSingleThreadExecutor()

    fun refresh(context: Context, session: String, token: String? = null) {
        if (!CloudSession.accepts(context, session) || !CloudSession.enabled(context)) return
        val app = context.applicationContext
        registrations.execute { updateToken(app, session, token) }
    }

    private fun updateToken(app: Context, session: String, token: String?) {
        if (!CloudSession.accepts(app, session)) return
        if (token == null && System.currentTimeMillis() - Settings.getFcmTokenLastUpdateTimestamp(app) <
            TimeUnit.DAYS.toMillis(1)) return
        val currentToken = token ?: firebaseToken() ?: return
        val users = mutableListOf<String?>()
        for (sim in gatewaySims) {
            if (!CloudSession.accepts(app, session)) return
            if (!Settings.getActiveStatus(app, sim)) continue
            val api = HttpSmsApiService.create(app, session) { Settings.getActiveStatus(app, sim) }
            val phone = api.updateFcmToken(Settings.getPhoneNumber(app, sim), sim, currentToken).first
                ?: return
            users.add(phone.userID)
        }
        synchronized(CloudSession) {
            if (users.isEmpty() || !CloudSession.accepts(app, session)) return
            val stamp = Settings.session(app) ?: return
            if (stamp.acceptsRefresh(session, Settings.getUserID(app), users)) {
                Settings.saveToken(app, currentToken)
            } else {
                CloudSession.reject(app, session)
            }
        }
    }

    fun heartbeat(context: Context, id: String?): Boolean {
        if (!CloudSession.accepts(context, id)) return false
        val numbers = gatewaySims.filter { Settings.getActiveStatus(context, it) }
            .map { Settings.getPhoneNumber(context, it) }
        if (numbers.isEmpty()) return false
        val sent = runCatching {
            HttpSmsApiService.create(context, id).storeHeartbeat(numbers.toTypedArray(), Settings.isCharging(context))
        }.getOrDefault(false)
        synchronized(CloudSession) {
            if (!sent || !CloudSession.accepts(context, id)) return false
            Settings.setHeartbeatTimestampAsync(context, System.currentTimeMillis())
            return true
        }
    }

    fun resume(context: Context): Unit = synchronized(CloudSession) {
        val work = WorkManager.getInstance(context)
        if (!CloudSession.connected(context) && Settings.getApiKeyOrDefault(context).isNotBlank()) {
            // Old direct installs stored numbers but no trusted subscription IDs.
            if (CloudRegistration.legacyDirect(context)) discardOldWork(context) else CloudSession.disconnect(context, reconnect = true)
            return
        }
        val generation = CloudSession.id(context)
        val service = Intent(context, StickyNotificationService::class.java)
        if (generation == null || !CloudSession.enabled(context)) {
            context.stopService(service)
            return
        }
        val heartbeat = PeriodicWorkRequestBuilder<HeartbeatWorker>(15, TimeUnit.MINUTES)
            .setInputData(workDataOf(CloudSession.KEY to generation)).setConstraints(network).addTag(CloudSession.TAG).build()
        work.enqueueUniquePeriodicWork("cloud.heartbeat.$generation", ExistingPeriodicWorkPolicy.KEEP, heartbeat)
        runCatching { context.startForegroundService(service.putExtra(CloudSession.KEY, generation)) }
        refresh(context, generation)
    }

    fun discardOldWork(context: Context) {
        ForwardWorker.discardObservers(context)
        val work = WorkManager.getInstance(context)
        work.cancelUniqueWork(LEGACY_HEARTBEAT)
        work.cancelAllWorkByTag(Constants.TAG_PENDING_MMS_WORK)
        Settings.clearPendingMmsRecords(context)
    }
}
