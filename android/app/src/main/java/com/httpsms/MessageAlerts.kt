package com.httpsms

import android.Manifest
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Build
import android.os.Bundle
import androidx.core.app.NotificationCompat
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch

internal fun shouldAlert(thread: Long, visible: Long?, local: Boolean, allowed: Boolean) =
    local && allowed && visible != thread

private const val TAG = "conversation:"
private const val CHANNEL = "local.messages"
private const val ROW = "com.httpsms.notification.row"
private const val RECEIVED = "com.httpsms.notification.received"
private const val MAX_THREADS = 20
private val ownedTag = Regex("""conversation:\d+(?::(?:sms|mms):\d+:-?\d+:(?:true|false))?""")

internal fun messengerAlert(channel: String?, tag: String?, id: Int) =
    channel == CHANNEL && id == 0 && tag != null && ownedTag.matches(tag)

internal fun alertTag(row: LocalMessage) = "$TAG${row.threadId}"

internal data class ThreadAlert(val tag: String, val token: String, val order: Long)

internal fun threadAlert(row: LocalMessage, order: Long) =
    ThreadAlert(alertTag(row), "${key(row.mms, row.id)}:${row.date}:${row.failed}", order)

/** Serialized with NotificationManager calls so a stale read cannot cancel a replacement. */
internal class ThreadAlerts {
    private val posted = linkedMapOf<String, ThreadAlert>()

    fun restore(tag: String, token: String, order: Long = 0, cancel: (String) -> Unit) {
        publish(ThreadAlert(tag, token, order), cancel) {}
    }

    fun publish(alert: ThreadAlert, cancel: (String) -> Unit, notify: (ThreadAlert) -> Unit) {
        val previous = posted[alert.tag]
        if (previous != null && (previous.order > alert.order || previous == alert)) return
        if (previous == null && posted.size >= MAX_THREADS) {
            val oldest = posted.keys.first()
            cancel(oldest)
            posted.remove(oldest)
        }
        notify(alert)
        posted.remove(alert.tag)
        posted[alert.tag] = alert
    }

    fun read(row: LocalMessage, cancel: (String) -> Unit) {
        val alert = threadAlert(row, 0)
        if (posted[alert.tag]?.token != alert.token) return
        cancel(alert.tag)
        posted.remove(alert.tag)
    }

    fun clear(cancel: (String) -> Unit) {
        posted.keys.forEach(cancel)
        posted.clear()
    }
}

internal object MessageAlerts {
    private var book: ThreadAlerts? = null

    private fun owned(manager: NotificationManager) = manager.activeNotifications.filter {
        messengerAlert(it.notification.channelId, it.tag, it.id)
    }

    private fun threads(manager: NotificationManager): ThreadAlerts {
        book?.let { return it }
        val alerts = ThreadAlerts()
        // Android retains active notifications when the process is recreated.
        for (item in owned(manager).sortedBy { it.postTime }) {
            val token = item.notification.extras.getString(ROW)
            if (token == null || ':' in item.tag.removePrefix(TAG)) {
                manager.cancel(item.tag, item.id)
            } else {
                alerts.restore(item.tag, token, item.notification.extras.getLong(RECEIVED)) {
                    manager.cancel(it, 0)
                }
            }
        }
        book = alerts
        return alerts
    }

    private data class VisibleRow(
        val thread: Long, val key: String, val date: Long, val pending: Boolean, val failed: Boolean
    )

    private fun LocalMessage.identity() = VisibleRow(threadId, key(mms, id), date, pending, failed)
    private data class Viewport(val thread: Long?, val rows: Set<VisibleRow>)
    @Volatile private var visible = Viewport(null, emptySet())
    val visibleThread get() = visible.thread

    internal fun display(message: LocalMessage?, rows: List<LocalMessage> = listOfNotNull(message)) {
        visible = Viewport(message?.threadId, rows.mapTo(mutableSetOf()) { it.identity() })
    }

    internal fun showing(message: LocalMessage) = message.identity() in visible.rows

    internal fun show(context: Context, message: LocalMessage, order: Long = message.date) {
        if (message.read || !context.localAccess() || showing(message)) return
        if (visibleThread != message.threadId) return post(context, message, order)

        // The provider can notify us before Compose lays out the new row. Give the live
        // timeline one refresh, but alert if the user has left or is reading older rows.
        val app = context.applicationContext
        val identity = message.identity()
        val id = message.id
        val mms = message.mms
        CoroutineScope(Dispatchers.IO).launch {
            delay(500)
            runCatching {
                val fresh = MessageStore.get(app, mms, id)
                if (fresh != null && !fresh.read && fresh.identity() == identity) post(app, fresh, order)
            }
        }
    }

    internal fun openIntent(context: Context, thread: Long): Intent? =
        context.packageManager.getLaunchIntentForPackage(context.packageName)?.apply {
            action = "${context.packageName}.conversation.$thread"
            addFlags(Intent.FLAG_ACTIVITY_CLEAR_TOP or Intent.FLAG_ACTIVITY_SINGLE_TOP)
            putExtra("thread_id", thread)
        }

    @Synchronized
    private fun post(context: Context, message: LocalMessage, order: Long) {
        val thread = message.threadId
        if (Build.VERSION.SDK_INT >= 33 &&
            context.checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED) return
        val manager = context.getSystemService(NotificationManager::class.java)
        manager.createNotificationChannel(NotificationChannel(CHANNEL, "Messages", NotificationManager.IMPORTANCE_HIGH))
        val intent = openIntent(context, thread) ?: return
        val open = PendingIntent.getActivity(context, 0, intent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE)
        val alert = threadAlert(message, order)
        val notification = NotificationCompat.Builder(context, CHANNEL)
            .setSmallIcon(android.R.drawable.stat_notify_chat)
            .addExtras(Bundle().apply {
                putString(ROW, alert.token)
                putLong(RECEIVED, order)
            })
            .setContentTitle(message.address.ifBlank { "New message" })
            .setContentText(message.text.ifBlank { "Picture message" })
            .setContentIntent(open)
            .setCategory(NotificationCompat.CATEGORY_MESSAGE)
            .setVisibility(NotificationCompat.VISIBILITY_PRIVATE)
            .build()
        if (shouldAlert(thread, thread.takeIf { showing(message) }, context.localAccess(), manager.areNotificationsEnabled())) {
            val fresh = MessageStore.get(context, message.mms, message.id) ?: return
            if (!fresh.read && fresh.identity() == message.identity() && !showing(fresh)) {
                threads(manager).publish(alert, { manager.cancel(it, 0) }) {
                    manager.notify(it.tag, 0, notification)
                }
            }
        }
    }

    @Synchronized
    fun clear(context: Context, row: LocalMessage) {
        val manager = context.getSystemService(NotificationManager::class.java)
        threads(manager).read(row) { manager.cancel(it, 0) }
    }

    @Synchronized
    fun clearAll(context: Context) {
        display(null)
        val manager = context.getSystemService(NotificationManager::class.java)
        book?.clear { manager.cancel(it, 0) }
        book = null
        owned(manager).forEach { manager.cancel(it.tag, it.id) }
    }
}
