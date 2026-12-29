package com.httpsms

import android.content.ContentUris
import android.content.Context
import android.net.Uri
import android.provider.Telephony
import android.provider.Telephony.Mms
import android.provider.Telephony.Sms
import androidx.core.content.contentValuesOf
import com.google.android.mms.pdu_alt.PduHeaders
import java.util.UUID

object MessageSender {
    /** Call on IO. Returns the thread after handoff, not confirmation from the carrier. */
    fun send(context: Context, address: String, text: String, picture: Uri?, subscriptionId: Int): Long {
        check(allowed(context, true, subscriptionId, null))
        val carrier = SmsManagerService(context, subscriptionId)
        val content = SendContent(text, listOfNotNull(picture?.let { carrier.picture(it, text) }))
        return dispatch(context, address, content, subscriptionId, null, carrier)
    }

    internal fun sendApi(context: Context, ticket: SendTicket, address: String, content: SendContent) {
        check(ticket.allowed(context))
        dispatch(context, address, content, ticket.sub, ticket, SmsManagerService(context, ticket.sub))
    }

    private fun allowed(context: Context, local: Boolean, sub: Int, ticket: SendTicket?): Boolean {
        if (SmsAccess.isDefault(context) != local || !SmsAccess.gatewayAllowed(context)) return false
        val active = SmsAccess.subscriptions(context)?.values ?: return false
        if (outgoingSubscription(active, sub, -1) != sub) return false
        return ticket?.allowed(context) ?: local
    }

    private fun dispatch(
        context: Context, rawAddress: String, content: SendContent, sub: Int, ticket: SendTicket?, carrier: SmsManagerService
    ): Long {
        val address = requireNotNull(destination(rawAddress))
        val local = ticket == null || SmsAccess.isDefault(context)
        val mms = content.media.isNotEmpty()
        require(mms || content.text.isNotBlank())
        val token = UUID.randomUUID().toString()
        val parts = if (mms) buildList {
            if (content.text.isNotEmpty()) add(MediaPart("text/plain", "text.txt", content.text.toByteArray()))
            addAll(content.media)
        } else emptyList()
        val pdu = if (mms) carrier.compose(address, parts, token) else null
        if (pdu != null && ticket == null) require(pdu.size <= carrier.maxBytes)
        val segments = if (!mms) carrier.divide(content.text) else null
        val record = SendRecord(token, mms, ticket, SendProgress.start(segments?.size ?: 1))
        val ledger = MessageLedger.get(context)
        val handoff = if (segments == null) carrier.prepareMms(record) else carrier.prepareSms(record, address, segments)
        try {
            return dispatchSend(local, { allowed(context, local, sub, ticket) }, {
                if (!ledger.reserveSend(context, record)) false else {
                    SendResultReceiver.scheduleRecovery(context, token)
                    if (pdu != null) {
                        val file = SmsManagerService.pduFile(context, token)
                        file.parentFile?.mkdirs()
                        file.writeBytes(pdu)
                    }
                    true
                }
            }, {
                insert(context, record, sub, address, content.text, parts, pdu?.size ?: 0)
            }, handoff)
        } catch (e: Exception) {
            SendResultReceiver.result(context, token, 0, false, false, "SEND_FAILED")
            throw e
        }
    }

    private fun insert(
        context: Context, record: SendRecord, sub: Int, address: String, text: String, parts: List<MediaPart>, size: Int
    ): Long {
        check(context.localAccess())
        val thread = Telephony.Threads.getOrCreateThreadId(context, address)
        val now = System.currentTimeMillis()
        val values = contentValuesOf("thread_id" to thread, "sub_id" to sub, "read" to 1, "seen" to 1)
        val uri = if (record.mms) {
            values.put("date", now / 1000)
            values.put("msg_box", Mms.MESSAGE_BOX_OUTBOX)
            values.put("m_type", PduHeaders.MESSAGE_TYPE_SEND_REQ)
            values.put("tr_id", record.token)
            values.put("ct_t", "application/vnd.wap.multipart.related")
            values.put("m_size", size)
            Mms.Outbox.CONTENT_URI
        } else {
            values.put("date", now)
            values.put("type", Sms.MESSAGE_TYPE_OUTBOX)
            values.put("address", address)
            values.put("body", text)
            values.put("status", Sms.STATUS_PENDING)
            Sms.Outbox.CONTENT_URI
        }
        check(allowed(context, true, sub, record.ticket))
        val resolver = context.contentResolver
        val inserted = checkNotNull(resolver.insert(uri, values))
        val id = ContentUris.parseId(inserted)
        try {
            if (record.mms) {
                check(context.localAccess())
                MmsStorage.address(context, id, PduHeaders.TO, address)
                parts.forEachIndexed { index, part ->
                    MmsStorage.part(context, id, index, part.type, part.data,
                        name = part.name, contentId = part.name, location = part.name)
                }
            }
            val stamp = checkNotNull(MessageStore.identity(context, record.mms, id))
            MessageLedger.get(context).bindSend(record.token, id, stamp)
            if (record.ticket != null) MessageStore.recordApiOrigin(context, record.mms, id)
        } catch (e: Exception) {
            if (context.localAccess()) resolver.delete(inserted, null, null)
            throw e
        }
        return thread
    }
}
