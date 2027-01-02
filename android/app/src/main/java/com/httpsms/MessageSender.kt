package com.httpsms

import android.content.ContentUris
import android.content.Context
import android.net.Uri
import android.provider.Telephony
import android.provider.Telephony.Mms
import android.provider.Telephony.Sms
import androidx.core.content.contentValuesOf
import com.google.android.mms.pdu_alt.PduHeaders
import com.google.android.mms.pdu_alt.SendReq
import java.util.UUID

private data class OutboxMessage(
    val sub: Int, val address: String, val text: String, val parts: List<MediaPart>, val size: Int
)

internal object MessageSender {
    /** Call on IO. Returns the thread after handoff, not confirmation from the carrier. */
    fun send(context: Context, address: String, text: String, picture: Uri?, subscriptionId: Int): Long {
        check(allowed(context, true, subscriptionId, null))
        val carrier = SmsManagerService(context, subscriptionId)
        val content = SendContent(text, listOfNotNull(picture?.let { carrier.picture(it, text) }))
        return dispatch(context, address, content, null, carrier)
    }

    internal fun sendApi(context: Context, ticket: SendTicket, address: String, content: SendContent) {
        check(ticket.allowed(context))
        dispatch(context, address, content, ticket, SmsManagerService(context, ticket.sub))
    }

    private fun allowed(context: Context, local: Boolean, sub: Int, ticket: SendTicket?): Boolean {
        if (SmsAccess.isDefault(context) != local || !SmsAccess.gatewayAllowed(context)) return false
        val active = SmsAccess.subscriptions(context)?.values ?: return false
        if (outgoingSubscription(active, sub, -1) != sub) return false
        return ticket?.allowed(context) ?: local
    }

    private fun dispatch(
        context: Context, rawAddress: String, content: SendContent, ticket: SendTicket?, carrier: SmsManagerService
    ): Long {
        val sub = carrier.sub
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
        return runCatching {
            dispatchSend(local, { allowed(context, local, sub, ticket) }, {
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
                insert(context, record, OutboxMessage(sub, address, content.text, parts, pdu?.size ?: 0))
            }) {
                // Beyond this checkpoint a crash may mean the carrier already accepted the send.
                if (local) ledger.releaseToCarrier(token)
                handoff()
            }
        }.onFailure {
            if (it is Exception) SendResultReceiver.failed(context, token, "SEND_FAILED")
        }.getOrThrow()
    }

    private fun insert(context: Context, record: SendRecord, message: OutboxMessage): Long {
        val (sub, address, text, parts, size) = message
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
        val ledger = MessageLedger.get(context)
        ledger.prepare(record.token, OutboxPreparation(now, sub,
            if (record.mms) record.token else outgoingStamp(sub, address, text)))
        val inserted = checkNotNull(resolver.insert(uri, values))
        val id = ContentUris.parseId(inserted)
        runCatching {
            if (record.mms) {
                check(context.localAccess())
                MmsStorage.address(context, id, PduHeaders.TO, address)
                parts.forEachIndexed { index, part ->
                    MmsStorage.part(context, id, index, StoredPart(part.type, part.data,
                        name = part.name, contentId = part.name, location = part.name))
                }
            }
            val stamp = checkNotNull(MessageStore.identity(context, record.mms, id))
            ledger.bindSend(record.token, id, stamp)
            if (record.ticket != null) MessageStore.recordApiOrigin(context, record.mms, id)
        }.onFailure {
            if (it is Exception && context.localAccess()) resolver.delete(inserted, null, null)
        }.getOrThrow()
        return thread
    }

    internal fun recoverPreparation(context: Context, record: SendRecord) {
        val preparation = checkNotNull(record.preparation)
        check(context.localAccess())
        val resolver = context.contentResolver
        val uri = if (record.mms) Mms.Outbox.CONTENT_URI else Sms.Outbox.CONTENT_URI
        val fields = if (record.mms) arrayOf("_id", "tr_id") else arrayOf("_id", "address", "body")
        val date = if (record.mms) preparation.date / 1000 else preparation.date
        val candidates = checkNotNull(resolver.query(uri, fields,
            "creator = ? AND sub_id = ? AND date = ?",
            arrayOf(context.packageName, preparation.sub.toString(), date.toString()), null)).use { cursor ->
            buildList {
                while (cursor.moveToNext()) {
                    val match = if (record.mms) cursor.getString(1) == record.token
                    else preparation.matches(date, preparation.sub, cursor.getString(1).orEmpty(), cursor.getString(2).orEmpty())
                    if (match) add(cursor.getLong(0))
                }
            }
        }
        val id = candidates.singleOrNull() ?: return
        if (record.row >= 0 && record.row != id) return
        if (record.mms && record.row < 0) restoreParts(context, record.token, id)
        val stamp = checkNotNull(MessageStore.identity(context, record.mms, id))
        if (record.stamp != null && record.stamp != stamp) return
        MessageLedger.get(context).bindSend(record.token, id, stamp)
        if (record.ticket != null) MessageStore.recordApiOrigin(context, record.mms, id)
    }

    private fun restoreParts(context: Context, token: String, id: Long) {
        val file = SmsManagerService.pduFile(context, token)
        if (!file.exists()) return
        val request = checkNotNull(MmsParser.decode(file.readBytes()) as? SendReq)
        check(request.transactionId.toString(Charsets.UTF_8) == token && context.localAccess())
        val address = request.to.single().string
        val body = request.body
        context.contentResolver.delete(Uri.parse("content://mms/$id/addr"), null, null)
        context.contentResolver.delete(Uri.parse("content://mms/$id/part"), null, null)
        MmsStorage.address(context, id, PduHeaders.TO, address)
        for (index in 0 until body.partsNum) {
            val part = body.getPart(index)
            MmsStorage.part(context, id, index, StoredPart(part.contentType.toString(Charsets.UTF_8),
                part.data, part.charset, part.name?.toString(Charsets.UTF_8)))
        }
    }
}
