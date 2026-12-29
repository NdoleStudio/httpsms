package com.httpsms

import android.app.Activity
import android.content.Context
import android.content.Intent
import androidx.work.WorkManager
import com.httpsms.services.StickyNotificationService
import java.util.UUID

internal val gatewaySims = listOf(Constants.SIM1, Constants.SIM2)

internal fun Context.openCloud() {
    val target = if (CloudSession.connected(this)) MainActivity::class.java else LoginActivity::class.java
    val intent = Intent(this, target)
    if (this !is Activity) intent.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
    startActivity(intent)
}

internal class SessionStamp(
    val id: String = UUID.randomUUID().toString(),
    val startedAt: Long = System.currentTimeMillis()
) {
    fun acceptsRefresh(current: String?, owner: String, users: List<String?>) =
        AccessPolicy.sameSession(id, current) && owner.isNotBlank() &&
            users.isNotEmpty() && users.all { it == owner }
}

internal object CloudSession {
    const val KEY = "cloud.session"
    const val TAG = "cloud.work"

    /** A saved login may be paused. Use [id] or [accepts] to authorize gateway work. */
    fun connected(context: Context) = Settings.session(context) != null

    /** Missing subscriptions pause the session; a confirmed SIM replacement invalidates it. */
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
        return Settings.registered(context)[gatewaySims.indexOf(sim)]
    }

    fun enabled(context: Context) = gatewaySims.any { Settings.getActiveStatus(context, it) }

    @Synchronized
    fun roleChanged(context: Context) {
        if (SmsAccess.play && !SmsAccess.isDefault(context)) CloudRegistration.invalidate()
        if (SmsAccess.play && connected(context)) {
            Settings.rotateSession(context, SessionStamp())
            WorkManager.getInstance(context).cancelAllWorkByTag(TAG)
            CloudTasks.discardOldWork(context)
        }
        CloudTasks.resume(context)
    }

    @Synchronized
    internal fun reject(context: Context, generation: String?) {
        if (AccessPolicy.sameSession(generation, Settings.session(context)?.id)) {
            disconnect(context, reconnect = true)
        }
    }

    @Synchronized
    fun logout(context: Context) = disconnect(context, reconnect = false)

    @Synchronized
    internal fun disconnect(context: Context, reconnect: Boolean) {
        CloudRegistration.invalidate()
        Settings.clearCloud(context, reconnect)
        context.stopService(Intent(context, StickyNotificationService::class.java))
        WorkManager.getInstance(context).cancelAllWorkByTag(TAG)
        CloudTasks.discardOldWork(context)
    }
}
