package com.httpsms

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.provider.Telephony.Sms.Intents
import android.telephony.SubscriptionManager
import com.google.android.mms.pdu_alt.NotificationInd
import com.google.android.mms.pdu_alt.RetrieveConf
import timber.log.Timber
import java.util.concurrent.Executors

internal data class Delivery(
    val digest: String, val observer: Boolean, val ticket: ForwardTicket?, val received: Long
)

internal fun routeDelivery(
    delivery: Delivery,
    receipts: ReceiptBook,
    forward: (ForwardTicket) -> Unit,
    insert: (Long) -> Long,
    stored: (Long, Long, String?) -> Unit
) {
    val (digest, observer, ticket, now) = delivery
    val fresh = DeliveryReceipt(now, !observer, if (observer) null else ticket?.session)
    val previous = receipts.reserve(digest, fresh)
    if (observer) {
        if (previous == null) ticket?.let(forward)
        return
    }
    val original = previous ?: fresh
    if (!original.needsInsert) return
    val id = insert(original.received)
    stored(id, original.received, original.session?.takeIf { it == ticket?.session })
    receipts.inserted(digest)
}

internal fun receivingSubscription(sub: Int, slot: Int, active: Map<Int, Int>?): Int = when {
    sub >= 0 -> sub
    slot >= 0 -> active?.get(slot) ?: -1
    else -> active?.values?.singleOrNull() ?: -1
}

/** Handles system SMS delivery while httpSMS owns the default SMS role. */
class LocalDelivery : DeliveryReceiver(Intents.SMS_DELIVER_ACTION, mms = false) {
    /** Receives carrier WAP pushes for the default SMS app. */
    class Mms : DeliveryReceiver(Intents.WAP_PUSH_DELIVER_ACTION, mms = true)

    /** Publishes a stored delivery to local alerts and, when authorized, Cloud. */
    companion object {
        internal fun delivered(context: Context, mms: Boolean, id: Long, now: Long, session: String?) {
            if (!context.localAccess()) return
            val row = MessageStore.get(context, mms, id) ?: return
            runCatching { MessageAlerts.show(context, row, now) }
            if (session == null) return
            val ticket = ForwardTicket(session, row.subscriptionId, false)
            if (ticket.registeredSim(context, now) == null) return
            val stamp = MessageStore.identity(context, mms, id) ?: return
            ForwardWorker.enqueue(context, PendingForward(ticket, now, mms, id, stamp))
        }
    }
}

/** Serializes telephony broadcasts and captures forwarding consent at receipt time. */
abstract class DeliveryReceiver(
    private val action: String,
    private val mms: Boolean,
    private val observer: Boolean = false
) : BroadcastReceiver() {
    private companion object {
        val deliveries = Executors.newSingleThreadExecutor()
    }

    private fun allowed(context: Context) = if (observer) !SmsAccess.play && !SmsAccess.isDefault(context)
        else SmsAccess.isDefault(context)

    override fun onReceive(context: Context, intent: Intent) {
        val now = System.currentTimeMillis()
        if (intent.action != action || !allowed(context)) return
        val sub = subscription(context, intent)
        val ticket = runCatching {
            CloudSession.id(context)?.let { ForwardTicket(it, sub, observer) }?.takeIf {
                now >= CloudSession.startedAt(context) && it.sim(context, now) != null
            }
        }.getOrNull()
        val pending = goAsync()
        deliveries.execute {
            try {
                stage(context, intent, sub, now, ticket)
            } catch (_: Exception) {
                Timber.w("Unable to process incoming delivery")
            } finally {
                pending.finish()
            }
        }
    }

    private fun stage(context: Context, intent: Intent, sub: Int, now: Long, ticket: ForwardTicket?) {
        val data = if (mms) intent.getByteArrayExtra("data") else null
        @Suppress("DEPRECATION")
        val parts = if (mms) listOf(data ?: return)
            else (intent.extras?.get("pdus") as? Array<*>)?.map { it as ByteArray } ?: return
        if (parts.isEmpty() || mms && !acceptDownload(true, parts.first().size.toLong())) return
        val pdu = data?.let(MmsParser::decode)
        if (mms && pdu !is NotificationInd && pdu !is RetrieveConf) return
        val digest = if (pdu is NotificationInd) {
            notificationReceipt(sub, pdu.transactionId?.toString(Charsets.UTF_8).orEmpty(),
                pdu.contentLocation?.toString(Charsets.UTF_8).orEmpty(), parts.first())
        } else receipt(mms, sub, parts)
        val item = Inbound(mms, sub, now, ticket?.session, intent.getStringExtra("format").orEmpty(), parts)
        if (!observer) InboundWorker.stage(context, digest, item)
        else if (allowed(context)) ForwardWorker.observe(context, digest, ticket, item)
    }

    private fun subscription(context: Context, intent: Intent): Int {
        val sub = intent.getIntExtra(SubscriptionManager.EXTRA_SUBSCRIPTION_INDEX,
            intent.getIntExtra("subscription", -1))
        if (sub >= 0) return sub
        val slot = intent.getIntExtra("android.telephony.extra.SLOT_INDEX", intent.getIntExtra("slot", -1))
        return receivingSubscription(sub, slot, SmsAccess.subscriptions(context))
    }
}
