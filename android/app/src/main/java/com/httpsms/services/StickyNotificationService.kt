package com.httpsms.services

import android.app.*
import android.content.Context
import android.content.Intent
import android.os.IBinder
import com.httpsms.CloudSession
import com.httpsms.MainActivity
import com.httpsms.R
import timber.log.Timber

class StickyNotificationService: Service() {
    override fun onBind(intent: Intent?): IBinder? {
        Timber.d("Some component want to bind with the service [${intent?.action}]")
        return null
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        val generation = intent?.getStringExtra(CloudSession.KEY)
        if (!CloudSession.accepts(this, generation) || !CloudSession.enabled(this)) {
            stopSelf(startId)
            return START_NOT_STICKY
        }
        startForeground(1, createNotification())
        return START_REDELIVER_INTENT
    }


    private fun createNotification(): Notification {
        val notificationChannelId = "sticky_notification_channel"

        // depending on the Android API that we're dealing with we will have
        // to use a specific method to create the notification
        val notificationManager = getSystemService(Context.NOTIFICATION_SERVICE) as NotificationManager
        val channel = NotificationChannel(
            notificationChannelId,
            notificationChannelId,
            NotificationManager.IMPORTANCE_LOW
        ).apply {
            enableVibration(false)
            setShowBadge(false)
        }
        notificationManager.createNotificationChannel(channel)

        val pendingIntent: PendingIntent = Intent(this, MainActivity::class.java).let {
                notificationIntent -> PendingIntent.getActivity(
            this,
            0,
            notificationIntent,
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT)
        }

        val builder: Notification.Builder = Notification.Builder(
            this,
            notificationChannelId
        )

        return builder
            .setContentTitle("httpSMS Listener")
            .setContentText("httpSMS is listening for sent and received SMS messages in the background.")
            .setContentIntent(pendingIntent)
            .setOngoing(true)
            .setSmallIcon(R.drawable.ic_stat_name)
            .build()
    }
}
