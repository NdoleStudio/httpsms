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

internal fun shouldAlert(thread: Long, visible: Long?, local: Boolean, allowed: Boolean) =
    local && allowed && visible != thread

object MessageAlerts {
    private const val CHANNEL = "local.messages"
    private const val TAG = "conversation:"
    @Volatile var visibleThread: Long? = null

    internal fun show(context: Context, message: LocalMessage) {
        val thread = message.threadId
        if (message.read || !context.localAccess()) return
        if (visibleThread == thread) {
            MessageStore.markRead(context, thread)
            return
        }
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
            .setContentTitle(message.address.ifBlank { "New message" })
            .setContentText(message.text.ifBlank { "Picture message" })
            .setContentIntent(open)
            .setAutoCancel(true)
            .setCategory(NotificationCompat.CATEGORY_MESSAGE)
            .setVisibility(NotificationCompat.VISIBILITY_PRIVATE)
            .build()
        if (shouldAlert(thread, visibleThread, context.localAccess(), manager.areNotificationsEnabled())) {
            manager.notify("$TAG$thread", 0, notification)
        }
    }

    fun clear(context: Context, threadId: Long) {
        context.getSystemService(NotificationManager::class.java).cancel("$TAG$threadId", 0)
    }

    fun clearAll(context: Context) {
        visibleThread = null
        val manager = context.getSystemService(NotificationManager::class.java)
        manager.activeNotifications.filter { it.tag?.startsWith(TAG) == true }.forEach { manager.cancel(it.tag, it.id) }
    }
}
