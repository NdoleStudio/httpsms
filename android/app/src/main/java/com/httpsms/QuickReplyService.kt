package com.httpsms

import android.app.Service
import android.content.Intent
import android.os.IBinder
import android.telephony.SubscriptionManager
import android.telephony.TelephonyManager
import java.util.concurrent.Executors

class QuickReplyService : Service() {
    private val executor = Executors.newSingleThreadExecutor()

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        executor.execute {
            try {
                if (intent?.action != TelephonyManager.ACTION_RESPOND_VIA_MESSAGE || !localAccess()) return@execute
                val uri = intent.data ?: return@execute
                if (uri.scheme !in listOf("sms", "smsto", "mms", "mmsto")) return@execute
                val address = destination(uri.schemeSpecificPart ?: return@execute) ?: return@execute
                val text = intent.getCharSequenceExtra(Intent.EXTRA_TEXT)?.toString() ?: return@execute
                if (text.isBlank()) return@execute
                val key = listOf(SubscriptionManager.EXTRA_SUBSCRIPTION_INDEX, "subscription")
                    .firstOrNull(intent::hasExtra)
                val selected = key?.let { intent.getIntExtra(it, -1) }
                val active = SmsAccess.subscriptions(this)?.values ?: return@execute
                val sub = outgoingSubscription(active, selected, SubscriptionManager.getDefaultSmsSubscriptionId())
                    ?: return@execute
                MessageSender.send(this, address, text, null, sub)
            } catch (_: Exception) {
                // A rejected quick response must not be automatically redelivered.
            } finally {
                stopSelfResult(startId)
            }
        }
        return START_NOT_STICKY
    }

    override fun onDestroy() {
        executor.shutdown()
        super.onDestroy()
    }
}
