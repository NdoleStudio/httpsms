package com.httpsms

import android.Manifest
import android.content.ContentUris
import android.content.ContentValues
import android.content.Context
import android.content.pm.PackageManager
import android.provider.Telephony
import android.provider.Telephony.Mms
import android.provider.Telephony.Sms
import androidx.core.content.contentValuesOf
import com.google.android.mms.pdu_alt.PduHeaders

private const val BY_ID = "_id = ?"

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

internal data class IncomingText(val sender: String, val body: String, val sent: Long)

internal object MessageStore {
    internal const val DOWNLOAD_FAILED = 0x87
    internal const val DOWNLOAD_PENDING = 0x83

    internal fun identity(context: Context, mms: Boolean, id: Long): String? =
        rows(context, mms, BY_ID, arrayOf(id.toString())).use {
            if (it.moveToFirst()) it.stamp(mms) else null
        }

    internal fun completionStamp(context: Context, request: Download, update: ContentValues): String =
        rows(context, true, BY_ID, arrayOf(request.id.toString())).use {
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
        rows(context, mms, BY_ID, arrayOf(id.toString())).use {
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

    /** Returns the newest [limit] SMS and MMS rows in chronological display order. */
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

    internal fun insertSms(context: Context, sub: Int, text: IncomingText, now: Long): Long {
        val (sender, body, sent) = text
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
