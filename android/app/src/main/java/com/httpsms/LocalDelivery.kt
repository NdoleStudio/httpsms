package com.httpsms

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.provider.Telephony.Sms.Intents
import android.telephony.SubscriptionManager
import com.google.android.mms.pdu_alt.NotificationInd
import timber.log.Timber
import java.util.concurrent.Executors

internal fun routeDelivery(
    digest: String,
    observer: Boolean,
    ticket: ForwardTicket?,
    claim: (String) -> Boolean,
    forward: (ForwardTicket) -> Unit,
    store: (String?) -> Unit
) {
    // Even a disconnected observer consumes the receipt; a replay cannot acquire a later login.
    if (!claim(digest)) return
    if (observer) ticket?.let(forward) else store(ticket?.session)
}

internal fun receivingSubscription(sub: Int, slot: Int, active: Map<Int, Int>?): Int = when {
    sub >= 0 -> sub
    slot >= 0 -> active?.get(slot) ?: -1
    else -> active?.values?.singleOrNull() ?: -1
}

class LocalDelivery : DeliveryReceiver(Intents.SMS_DELIVER_ACTION, mms = false) {
    class Mms : DeliveryReceiver(Intents.WAP_PUSH_DELIVER_ACTION, mms = true)

    companion object {
        internal fun delivered(context: Context, mms: Boolean, id: Long, now: Long, session: String?) {
            if (!context.localAccess()) return
            val row = MessageStore.get(context, mms, id) ?: return
            runCatching { MessageAlerts.show(context, row) }
            if (session == null) return
            val ticket = ForwardTicket(session, row.subscriptionId, false)
            if (ticket.sim(context) == null) return
            val stamp = MessageStore.identity(context, mms, id) ?: return
            runCatching { ForwardWorker.enqueue(context, ticket, now, mms, id, stamp) }
                .onFailure { Timber.w("Unable to schedule forwarding") }
        }
    }
}

abstract class DeliveryReceiver(
    private val action: String,
    private val mms: Boolean,
    private val observer: Boolean = false
) : BroadcastReceiver() {
    companion object {
        private val deliveries = Executors.newSingleThreadExecutor()
    }

    private fun allowed(context: Context) = if (observer) !SmsAccess.play && !SmsAccess.isDefault(context)
        else context.localAccess()

    override fun onReceive(context: Context, intent: Intent) {
        val now = System.currentTimeMillis()
        if (intent.action != action || !allowed(context)) return
        val sub = subscription(context, intent)
        val session = CloudSession.id(context)
        val ticket = session?.let { ForwardTicket(it, sub, observer) }?.takeIf {
            now >= CloudSession.startedAt(context) && it.sim(context) != null
        }
        val pending = goAsync()
        deliveries.execute {
            try {
                if (!allowed(context)) return@execute
                val data = if (mms) intent.getByteArrayExtra("data") else null
                val messages = if (!mms) Intents.getMessagesFromIntent(intent).filterNotNull() else emptyList()
                val parts = if (mms) listOf(data ?: return@execute) else messages.map { it.pdu }
                if (parts.isEmpty() || mms && !acceptDownload(true, parts.first().size.toLong())) return@execute
                val pdu = data?.let(MmsParser::decode)
                val digest = if (pdu is NotificationInd) {
                    notificationReceipt(sub, pdu.transactionId?.toString(Charsets.UTF_8).orEmpty(),
                        pdu.contentLocation?.toString(Charsets.UTF_8).orEmpty(), parts.first())
                } else receipt(mms, sub, parts)
                val ledger = MessageLedger.get(context)
                if (mms && !observer) runCatching { IncomingMms.reconcile(context) }
                val sender = messages.firstOrNull()?.displayOriginatingAddress.orEmpty()
                fun body() = messages.joinToString("") { it.messageBody.orEmpty() }
                routeDelivery(digest, observer, ticket, { ledger.claim(it, now) }, { original ->
                    if (allowed(context)) ForwardWorker.observe(context, original, now, data, sender, body())
                }) { originalSession ->
                    if (mms) {
                        IncomingMms.receive(context, sub, now, originalSession, parts.first(), pdu)
                    } else {
                        val id = MessageStore.insertSms(context, sub, sender.ifBlank { "Unknown" },
                            body(), messages.first().timestampMillis, now)
                        LocalDelivery.delivered(context, false, id, now, originalSession)
                    }
                }
            } catch (_: Exception) {
                Timber.w("Unable to process incoming delivery")
            } finally {
                pending.finish()
            }
        }
    }

    private fun subscription(context: Context, intent: Intent): Int {
        val sub = intent.getIntExtra(SubscriptionManager.EXTRA_SUBSCRIPTION_INDEX,
            intent.getIntExtra("subscription", -1))
        if (sub >= 0) return sub
        val slot = intent.getIntExtra("android.telephony.extra.SLOT_INDEX", intent.getIntExtra("slot", -1))
        return receivingSubscription(sub, slot, SmsAccess.subscriptions(context))
    }
}
