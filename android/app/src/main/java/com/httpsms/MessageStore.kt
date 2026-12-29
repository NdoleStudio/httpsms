package com.httpsms

import android.Manifest
import android.content.ContentResolver
import android.content.ContentUris
import android.content.Context
import android.content.pm.PackageManager
import android.database.Cursor
import android.net.Uri
import android.os.Bundle
import android.provider.Telephony
import android.provider.Telephony.Mms
import android.provider.Telephony.Sms
import androidx.core.content.contentValuesOf
import com.google.android.mms.pdu_alt.PduHeaders

internal fun Context.localAccess() = SmsAccess.isDefault(this) &&
    checkSelfPermission(Manifest.permission.READ_SMS) == PackageManager.PERMISSION_GRANTED

internal fun readSelection(mms: Boolean): String {
    val unread = "thread_id = ? AND (read = 0 OR seen = 0) AND (date < ? OR (date = ? AND _id <= ?))"
    return if (!mms) unread else
        "$unread AND (m_type != ${PduHeaders.MESSAGE_TYPE_NOTIFICATION_IND} OR st = ${MessageStore.DOWNLOAD_FAILED})"
}

// A provider insert can race a previously rendered page. MMS dates have only second precision.
internal fun readBoundary(rows: List<LocalMessage>, mms: Boolean): Array<String> {
    val latest = rows.last()
    val unit = if (mms) 1000L else 1L
    val date = latest.date / unit
    val lastId = rows.lastOrNull { it.mms == mms && it.date / unit == date }?.id ?: -1L
    return arrayOf(latest.threadId.toString(), date.toString(), date.toString(), lastId.toString())
}

internal fun threadPreviews(
    read: Map<Long, Boolean>,
    limit: Int,
    page: (Long, Boolean, Int) -> List<LocalMessage>
): List<LocalMessage> {
    val previews = read.keys.take(limit).flatMap { thread ->
        page(thread, false, 1) + page(thread, true, 1)
    }
    return conversations(previews.map { it.copy(read = it.read && read[it.threadId] != false) }, limit)
}

object MessageStore {
    internal const val DOWNLOAD_FAILED = 0x87
    internal const val DOWNLOAD_PENDING = 0x83
    private val smsFields = arrayOf("_id", "thread_id", "date", "date_sent", "read", "sub_id", "type", "address", "body")
    private val mmsFields = arrayOf("_id", "thread_id", "date", "date_sent", "read", "sub_id", "msg_box",
        "m_type", "st", "tr_id", "ct_l", "m_id", "sub")

    private fun Cursor.text(field: String) = getString(getColumnIndexOrThrow(field)).orEmpty()
    private fun Cursor.number(field: String) = getLong(getColumnIndexOrThrow(field))
    private fun Cursor.box(mms: Boolean) = number(if (mms) "msg_box" else "type").toInt()

    private fun Cursor.stamp(mms: Boolean): String {
        val fields = if (mms) mmsFields else smsFields
        // Folder, read state and delivery status can change while a callback is in flight.
        val data = fields.filterNot { it in listOf("read", "type", "msg_box", "st") }
            .map { text(it).toByteArray() } + (box(mms) == 1).toString().toByteArray()
        return receipt(mms, number("sub_id").toInt(), data)
    }

    private fun rows(context: Context, mms: Boolean, where: String, args: Array<String>, limit: Int = 1): Cursor {
        check(context.localAccess())
        val query = Bundle().apply {
            putString(ContentResolver.QUERY_ARG_SQL_SELECTION, where)
            putStringArray(ContentResolver.QUERY_ARG_SQL_SELECTION_ARGS, args)
            putString(ContentResolver.QUERY_ARG_SQL_SORT_ORDER, "date DESC, _id DESC")
            putInt(ContentResolver.QUERY_ARG_LIMIT, limit)
        }
        return checkNotNull(context.contentResolver.query(
            if (mms) Mms.CONTENT_URI else Sms.CONTENT_URI, if (mms) mmsFields else smsFields,
            query, null
        ))
    }

    internal fun identity(context: Context, mms: Boolean, id: Long): String? =
        rows(context, mms, "_id = ?", arrayOf(id.toString())).use {
            if (it.moveToFirst()) it.stamp(mms) else null
        }

    internal fun recordApiOrigin(context: Context, mms: Boolean, id: Long) {
        val stamp = checkNotNull(identity(context, mms, id))
        MessageLedger.get(context).remember(key(mms, id), Origin(stamp, true))
        changed(context, mms)
    }

    internal fun changed(context: Context, mms: Boolean) {
        context.contentResolver.notifyChange(if (mms) Mms.CONTENT_URI else Sms.CONTENT_URI, null)
    }

    internal fun get(context: Context, mms: Boolean, id: Long, stamp: String? = null): LocalMessage? =
        rows(context, mms, "_id = ?", arrayOf(id.toString())).use {
            if (it.moveToFirst() && (stamp == null || stamp == it.stamp(mms))) it.message(context, mms) else null
        }

    fun threads(context: Context, limit: Int): List<LocalMessage> {
        if (limit <= 0 || !context.localAccess()) return emptyList()
        IncomingMms.reconcile(context)
        SendResultReceiver.reconcile(context)
        val uri = Telephony.Threads.CONTENT_URI.buildUpon().appendQueryParameter("simple", "true").build()
        val read = mutableMapOf<Long, Boolean>()
        context.contentResolver.query(uri, arrayOf("_id", "read"), null, null, "date DESC")?.use {
            while (read.size < limit && it.moveToNext()) read[it.getLong(0)] = it.getInt(1) == 1
        }
        MessageLedger.get(context).prune(context) { mms, id -> identity(context, mms, id) }
        return threadPreviews(read, limit) { thread, mms, count -> page(context, thread, mms, count) }
    }

    fun messages(context: Context, threadId: Long, limit: Int): List<LocalMessage> {
        if (limit <= 0 || !context.localAccess()) return emptyList()
        IncomingMms.reconcile(context)
        SendResultReceiver.reconcile(context)
        return (page(context, threadId, false, limit) + page(context, threadId, true, limit))
            .sortedByDescending { it.date }.take(limit).reversed()
    }

    private fun page(context: Context, thread: Long, mms: Boolean, limit: Int): List<LocalMessage> {
        val box = if (mms) "msg_box" else "type"
        val selection = "thread_id = ? AND $box IN (1,2,4,5,6)" +
            if (mms) " AND m_type IN (128,130,132)" else ""
        return rows(context, mms, selection, arrayOf(thread.toString()), limit).use { cursor ->
            // Older providers may ignore QUERY_ARG_LIMIT; never advance beyond this thread's page.
            buildList {
                while (size < limit && cursor.moveToNext()) add(cursor.message(context, mms))
            }
        }
    }

    private fun Cursor.message(context: Context, mms: Boolean): LocalMessage {
        val id = number("_id")
        val box = box(mms)
        val outgoing = box != 1
        val notification = mms && number("m_type").toInt() == PduHeaders.MESSAGE_TYPE_NOTIFICATION_IND
        val failed = box == 5 || notification && number("st").toInt() == DOWNLOAD_FAILED
        val pending = box == 4 || box == 6 || notification && !failed
        val ledger = MessageLedger.get(context)
        val stamp = stamp(mms)
        val cloud = ledger.badge(key(mms, id), stamp)
        val retryable = failed && if (outgoing) ledger.failedPhoneSend(mms, id, stamp)
            else notification && ledger.download(id)?.stamp == stamp
        val row = LocalMessage(id, mms, number("thread_id"), if (mms) "" else text("address"),
            if (mms) "" else text("body"), number("date") * if (mms) 1000 else 1, outgoing,
            number("read") == 1L, text("sub_id").toIntOrNull() ?: -1, cloud, failed, pending,
            emptyList(), retryable = retryable)
        if (!mms) return row

        val addresses = mutableMapOf<Int, MutableList<String>>()
        val resolver = context.contentResolver
        resolver.query(Uri.parse("content://mms/$id/addr"), arrayOf("type", "address"), null, null, null)?.use {
            while (it.moveToNext()) {
                val address = MmsParser.cleanAddress(it.getString(1))
                if (address.isNotBlank()) addresses.getOrPut(it.getInt(0)) { mutableListOf() }.add(address)
            }
        }
        val to = addresses[PduHeaders.TO].orEmpty()
        val cc = addresses[PduHeaders.CC].orEmpty()
        val sender = if (outgoing) to.firstOrNull() else addresses[PduHeaders.FROM]?.firstOrNull()
        val pictures = mutableListOf<Uri>()
        val lines = mutableListOf<String>()
        if (notification) {
            lines += if (failed) "Picture message download failed" else "Downloading picture message…"
        } else {
            resolver.query(Uri.parse("content://mms/$id/part"), arrayOf("_id", "ct", "text"),
                null, null, "seq ASC")?.use {
                while (it.moveToNext()) {
                    val type = MmsParser.normalizeContentType(it.getString(1))
                    when {
                        type == "text/plain" -> it.getString(2)?.let(lines::add)
                        type.startsWith("image/") -> pictures += Uri.parse("content://mms/part/${it.getLong(0)}")
                        type != "application/smil" -> lines += "Unsupported attachment ($type)"
                    }
                }
            }
            if (lines.isEmpty() && pictures.isEmpty()) lines += text("sub").ifBlank { "Unsupported multimedia message" }
        }
        return row.copy(address = sender.orEmpty(), text = lines.joinToString("\n"), pictures = pictures,
            group = groupRecipients(outgoing, to, cc))
    }

    fun markRead(context: Context, rows: List<LocalMessage>) {
        val latest = rows.lastOrNull() ?: return
        for (uri in listOf(Sms.CONTENT_URI, Mms.CONTENT_URI)) {
            if (!context.localAccess() || !MessageAlerts.showing(latest)) return
            val mms = uri == Mms.CONTENT_URI
            context.contentResolver.update(uri, contentValuesOf("read" to 1, "seen" to 1),
                readSelection(mms), readBoundary(rows, mms))
        }
        if (MessageAlerts.showing(latest)) MessageAlerts.clear(context, latest.threadId)
    }

    internal fun insertSms(context: Context, sub: Int, sender: String, body: String, sent: Long, now: Long): Long {
        check(context.localAccess())
        val thread = Telephony.Threads.getOrCreateThreadId(context, sender)
        val values = contentValuesOf("address" to sender, "body" to body, "date" to now, "date_sent" to sent,
            "thread_id" to thread, "sub_id" to sub, "read" to 0, "seen" to 0, "type" to Sms.MESSAGE_TYPE_INBOX)
        return ContentUris.parseId(checkNotNull(context.contentResolver.insert(Sms.Inbox.CONTENT_URI, values)))
    }
}
