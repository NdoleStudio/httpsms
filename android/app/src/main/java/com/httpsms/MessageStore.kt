package com.httpsms

import android.Manifest
import android.content.ContentResolver
import android.content.ContentUris
import android.content.ContentValues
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
    val unread = "thread_id = ? AND _id = ? AND date = ? AND (read = 0 OR seen = 0)"
    return if (!mms) unread else
        "$unread AND (m_type != ${PduHeaders.MESSAGE_TYPE_NOTIFICATION_IND} OR st = ${MessageStore.DOWNLOAD_FAILED})"
}

internal fun readArguments(row: LocalMessage) = arrayOf(
    row.threadId.toString(), row.id.toString(), (if (row.mms) row.date / 1000 else row.date).toString()
)

internal fun threadPreviews(
    threads: Sequence<Pair<Long, Boolean>>,
    limit: Int,
    page: (Long, Boolean, Int) -> List<LocalMessage>
): List<LocalMessage> {
    return threads.mapNotNull { (thread, read) ->
        val rows = page(thread, false, 1) + page(thread, true, 1)
        rows.maxByOrNull { it.date }?.copy(read = read && rows.all { it.read })
    }.take(limit).sortedByDescending { it.date }.toList()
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

    private fun Cursor.stamp(mms: Boolean, update: ContentValues? = null): String {
        val fields = if (mms) mmsFields else smsFields
        // Folder, read state and delivery status can change while a callback is in flight.
        val data = fields.filterNot { it in listOf("read", "type", "msg_box", "st") }
            .map { field ->
                val value = if (update != null && update.containsKey(field)) update.getAsString(field).orEmpty()
                    else text(field)
                value.toByteArray()
            } + (box(mms) == 1).toString().toByteArray()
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

    internal fun completionStamp(context: Context, request: Download, update: ContentValues): String =
        rows(context, true, "_id = ?", arrayOf(request.id.toString())).use {
            check(it.moveToFirst() && it.stamp(true) == request.stamp)
            it.stamp(true, update)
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
        MessageLedger.get(context).prune(context) { mms, id -> identity(context, mms, id) }
        return context.contentResolver.query(uri, arrayOf("_id", "read"), null, null, "date DESC")?.use {
            val threads = sequence { while (it.moveToNext()) yield(it.getLong(0) to (it.getInt(1) == 1)) }
            threadPreviews(threads, limit) { thread, mms, count -> page(context, thread, mms, count) }
        }.orEmpty()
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
        // A late arrival may be backdated, so even a timestamp cutoff can acknowledge unseen rows.
        for (row in rows) {
            if (row.read || row.pending || !MessageAlerts.showing(row)) continue
            if (!context.localAccess()) return
            val uri = if (row.mms) Mms.CONTENT_URI else Sms.CONTENT_URI
            val changed = context.contentResolver.update(uri, contentValuesOf("read" to 1, "seen" to 1),
                readSelection(row.mms), readArguments(row))
            if (changed > 0) MessageAlerts.clear(context, row)
        }
    }

    internal fun insertSms(context: Context, sub: Int, sender: String, body: String, sent: Long, now: Long): Long {
        check(context.localAccess())
        // The provider may have committed even if the process died before receiving the URI.
        rows(context, false, "creator = ? AND type = 1 AND sub_id = ? AND date = ? AND date_sent = ? AND address = ? AND body = ?",
            arrayOf(context.packageName, sub.toString(), now.toString(), sent.toString(), sender, body)).use {
            if (it.moveToFirst()) return it.number("_id")
        }
        val thread = Telephony.Threads.getOrCreateThreadId(context, sender)
        val values = contentValuesOf("address" to sender, "body" to body, "date" to now, "date_sent" to sent,
            "thread_id" to thread, "sub_id" to sub, "read" to 0, "seen" to 0, "type" to Sms.MESSAGE_TYPE_INBOX)
        return ContentUris.parseId(checkNotNull(context.contentResolver.insert(Sms.Inbox.CONTENT_URI, values)))
    }
}
