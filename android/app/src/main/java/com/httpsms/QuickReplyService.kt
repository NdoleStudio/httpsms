package com.httpsms

import android.app.Service
import android.content.Intent
import android.os.IBinder
import android.telephony.SubscriptionManager
import android.telephony.TelephonyManager
import java.util.concurrent.Executors

/** Handles Android’s permission-protected call rejection replies without automatic redelivery. */
class QuickReplyService : Service() {
    private val executor = Executors.newSingleThreadExecutor()

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        executor.execute {
            try {
                reply(intent)
            } catch (_: Exception) {
                // A rejected quick response must not be automatically redelivered.
            } finally {
                stopSelfResult(startId)
            }
        }
        return START_NOT_STICKY
    }

    private fun reply(intent: Intent?) {
        if (intent?.action != TelephonyManager.ACTION_RESPOND_VIA_MESSAGE || !localAccess()) return
        val uri = intent.data ?: return
        if (uri.scheme !in listOf("sms", "smsto", "mms", "mmsto")) return
        val address = destination(uri.schemeSpecificPart ?: return) ?: return
        val text = intent.getCharSequenceExtra(Intent.EXTRA_TEXT)?.toString() ?: return
        if (text.isBlank()) return
        val key = listOf(SubscriptionManager.EXTRA_SUBSCRIPTION_INDEX, "subscription")
            .firstOrNull(intent::hasExtra)
        val selected = key?.let { intent.getIntExtra(it, -1) }
        val active = SmsAccess.subscriptions(this)?.values ?: return
        val sub = outgoingSubscription(active, selected, SubscriptionManager.getDefaultSmsSubscriptionId()) ?: return
        MessageSender.send(this, address, text, null, sub)
    }

    override fun onDestroy() {
        executor.shutdown()
        super.onDestroy()
    }
}
