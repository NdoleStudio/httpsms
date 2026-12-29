package com.httpsms

import android.content.ContentUris
import android.content.Context
import android.net.Uri
import android.provider.Telephony
import android.provider.Telephony.Mms
import androidx.core.content.contentValuesOf
import com.google.android.mms.pdu_alt.GenericPdu
import com.google.android.mms.pdu_alt.NotificationInd
import com.google.android.mms.pdu_alt.PduHeaders
import com.google.android.mms.pdu_alt.RetrieveConf

internal data class StoredPart(
    val type: String, val bytes: ByteArray, val charset: Int = 106, val name: String? = null,
    val contentId: String? = null, val location: String? = null
)

internal object MmsStorage {
    private fun row(id: Long) = ContentUris.withAppendedId(Mms.CONTENT_URI, id)
    private fun addresses(id: Long) = Uri.parse("content://mms/$id/addr")
    private fun parts(id: Long) = Uri.parse("content://mms/$id/part")

    fun pending(context: Context, sub: Int, now: Long, pdu: GenericPdu, digest: String): Long {
        check(context.localAccess())
        val from = MmsParser.cleanAddress(pdu.from?.string)
        val location = (pdu as? NotificationInd)?.contentLocation?.toString(Charsets.UTF_8).orEmpty()
        val transaction = (if (pdu is NotificationInd) pdu.transactionId else (pdu as RetrieveConf).transactionId)
            ?.toString(Charsets.ISO_8859_1).orEmpty().ifBlank { if (location.isEmpty()) digest else "" }
        val thread = Telephony.Threads.getOrCreateThreadId(context, from.ifBlank { "Unknown" })
        checkNotNull(context.contentResolver.query(Mms.Inbox.CONTENT_URI, arrayOf("_id"),
            "creator = ? AND sub_id = ? AND date = ? AND thread_id = ? AND m_type = ? AND tr_id = ? AND ct_l = ?",
            arrayOf(context.packageName, sub.toString(), (now / 1000).toString(), thread.toString(),
                PduHeaders.MESSAGE_TYPE_NOTIFICATION_IND.toString(), transaction, location), null)).use {
            if (it.moveToFirst()) return it.getLong(0)
        }
        val values = contentValuesOf(
            "thread_id" to thread, "sub_id" to sub, "date" to now / 1000,
            "msg_box" to Mms.MESSAGE_BOX_INBOX, "m_type" to PduHeaders.MESSAGE_TYPE_NOTIFICATION_IND,
            "read" to 0, "seen" to 0, "tr_id" to transaction, "ct_l" to location,
            "st" to MessageStore.DOWNLOAD_PENDING
        )
        return ContentUris.parseId(checkNotNull(context.contentResolver.insert(Mms.Inbox.CONTENT_URI, values)))
    }

    fun location(context: Context, id: Long): String? =
        context.contentResolver.query(row(id), arrayOf("ct_l"), null, null, null)?.use {
            if (it.moveToFirst()) it.getString(0) else null
        }

    fun transaction(context: Context, id: Long): ByteArray? =
        context.contentResolver.query(row(id), arrayOf("tr_id"), null, null, null)?.use {
            if (it.moveToFirst()) it.getString(0)?.toByteArray(Charsets.ISO_8859_1) else null
        }

    fun status(context: Context, id: Long, failed: Boolean) {
        check(context.localAccess())
        val state = if (failed) MessageStore.DOWNLOAD_FAILED else MessageStore.DOWNLOAD_PENDING
        context.contentResolver.update(row(id), contentValuesOf("st" to state, "read" to 0, "seen" to 0),
            "m_type = ?", arrayOf(PduHeaders.MESSAGE_TYPE_NOTIFICATION_IND.toString()))
    }

    internal fun address(context: Context, id: Long, type: Int, address: String) {
        checkNotNull(context.contentResolver.insert(addresses(id),
            contentValuesOf("address" to address, "type" to type, "charset" to 106)))
    }

    internal fun part(context: Context, id: Long, index: Int, source: StoredPart) = with(source) {
        check(context.localAccess())
        val inline = type == "text/plain" || type == "application/smil"
        val values = contentValuesOf("seq" to index, "ct" to type, "chset" to charset,
            "name" to name, "cid" to contentId, "cl" to location)
        if (inline) values.put("text", String(bytes, MmsParser.resolveCharset(charset)))
        val part = checkNotNull(context.contentResolver.insert(parts(id), values))
        if (!inline) checkNotNull(context.contentResolver.openOutputStream(part)).use { it.write(bytes) }
    }

    fun complete(context: Context, pending: LocalMessage, request: Download, pdu: RetrieveConf, size: Long) {
        val id = pending.id
        val body = pdu.body
        require((body?.partsNum ?: 0) <= 128)
        val from = MmsParser.cleanAddress(pdu.from?.string).ifBlank { pending.address }
        val to = pdu.to.orEmpty().map { MmsParser.cleanAddress(it.string) }.filter { it.isNotBlank() }
        val cc = pdu.cc.orEmpty().map { MmsParser.cleanAddress(it.string) }.filter { it.isNotBlank() }
        val participants = mutableSetOf(from.ifBlank { "Unknown" })
        if (groupRecipients(false, to, cc)) participants.addAll(to + cc)
        val thread = Telephony.Threads.getOrCreateThreadId(context, participants)
        val resolver = context.contentResolver
        check(context.localAccess())
        // Keep the notification row until every part is written. A restart replaces partial children.
        resolver.delete(parts(id), null, null)
        for (i in 0 until (body?.partsNum ?: 0)) {
            val item = body.getPart(i)
            val type = MmsParser.normalizeContentType(item.contentType?.toString(Charsets.UTF_8))
            part(context, id, i, StoredPart(type.ifBlank { "application/octet-stream" }, item.data ?: byteArrayOf(),
                item.charset, (item.name ?: item.filename)?.toString(Charsets.UTF_8),
                item.contentId?.toString(Charsets.UTF_8), item.contentLocation?.toString(Charsets.UTF_8)))
        }
        resolver.delete(addresses(id), null, null)
        if (from.isNotBlank()) address(context, id, PduHeaders.FROM, from)
        to.forEach { address(context, id, PduHeaders.TO, it) }
        cc.forEach { address(context, id, PduHeaders.CC, it) }
        val values = contentValuesOf(
            "thread_id" to thread, "date_sent" to pdu.date, "m_size" to size,
            "m_type" to PduHeaders.MESSAGE_TYPE_RETRIEVE_CONF, "st" to 0, "read" to 0, "seen" to 0,
            "ct_t" to pdu.contentType?.toString(Charsets.UTF_8),
            "m_id" to pdu.messageId?.toString(Charsets.UTF_8), "sub" to pdu.subject?.string
        )
        check(context.localAccess())
        // Record both identities before the provider switches the notification to a retrieved MMS.
        val stamp = MessageStore.completionStamp(context, request, values)
        MessageLedger.get(context).save(request.copy(completion = stamp, action = "complete"))
        check(resolver.update(row(id), values, "m_type = ?",
            arrayOf(PduHeaders.MESSAGE_TYPE_NOTIFICATION_IND.toString())) == 1)
    }
}
