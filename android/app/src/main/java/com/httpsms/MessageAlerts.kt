package com.httpsms

import android.Manifest
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Build
import androidx.core.app.NotificationCompat
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch

internal fun shouldAlert(thread: Long, visible: Long?, local: Boolean, allowed: Boolean) =
    local && allowed && visible != thread

private const val TAG = "conversation:"

internal fun alertTag(row: LocalMessage) =
    "$TAG${row.threadId}:${key(row.mms, row.id)}:${row.date}:${row.failed}"

object MessageAlerts {
    private const val CHANNEL = "local.messages"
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

    internal fun show(context: Context, message: LocalMessage) {
        if (message.read || !context.localAccess() || showing(message)) return
        if (visibleThread != message.threadId) return post(context, message)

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
                if (fresh != null && !fresh.read && fresh.identity() == identity) post(app, fresh)
            }
        }
    }

    @Synchronized
    private fun post(context: Context, message: LocalMessage) {
        val thread = message.threadId
        if (Build.VERSION.SDK_INT >= 33 &&
            context.checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED) return
        val manager = context.getSystemService(NotificationManager::class.java)
        manager.createNotificationChannel(NotificationChannel(CHANNEL, "Messages", NotificationManager.IMPORTANCE_HIGH))
        val intent = context.packageManager.getLaunchIntentForPackage(context.packageName) ?: return
        intent.action = "${context.packageName}.conversation.$thread"
        intent.addFlags(Intent.FLAG_ACTIVITY_CLEAR_TOP or Intent.FLAG_ACTIVITY_SINGLE_TOP)
        intent.putExtra("thread_id", thread)
        val open = PendingIntent.getActivity(context, 0, intent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE)
        val notification = NotificationCompat.Builder(context, CHANNEL)
            .setSmallIcon(android.R.drawable.stat_notify_chat)
            .setGroup("$TAG$thread")
            .setContentTitle(message.address.ifBlank { "New message" })
            .setContentText(message.text.ifBlank { "Picture message" })
            .setContentIntent(open)
            .setAutoCancel(true)
            .setCategory(NotificationCompat.CATEGORY_MESSAGE)
            .setVisibility(NotificationCompat.VISIBILITY_PRIVATE)
            .build()
        if (shouldAlert(thread, thread.takeIf { showing(message) }, context.localAccess(), manager.areNotificationsEnabled())) {
            val fresh = MessageStore.get(context, message.mms, message.id) ?: return
            if (!fresh.read && fresh.identity() == message.identity() && !showing(fresh)) {
                manager.notify(alertTag(fresh), 0, notification)
            }
        }
    }

    @Synchronized
    fun clear(context: Context, row: LocalMessage) {
        context.getSystemService(NotificationManager::class.java).cancel(alertTag(row), 0)
    }

    fun clearAll(context: Context) {
        display(null)
        val manager = context.getSystemService(NotificationManager::class.java)
        manager.activeNotifications.filter { it.tag?.startsWith(TAG) == true }.forEach { manager.cancel(it.tag, it.id) }
    }
}
