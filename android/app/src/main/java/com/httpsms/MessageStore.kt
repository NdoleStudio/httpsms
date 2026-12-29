package com.httpsms

import android.Manifest
import android.content.ContentUris
import android.content.Context
import android.content.pm.PackageManager
import android.database.Cursor
import android.net.Uri
import android.provider.Telephony
import android.provider.Telephony.Mms
import android.provider.Telephony.Sms
import androidx.core.content.contentValuesOf
import com.google.android.mms.pdu_alt.PduHeaders

internal fun Context.localAccess() = SmsAccess.isDefault(this) &&
    checkSelfPermission(Manifest.permission.READ_SMS) == PackageManager.PERMISSION_GRANTED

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

    private fun rows(context: Context, mms: Boolean, where: String, args: Array<String>): Cursor {
        check(context.localAccess())
        return checkNotNull(context.contentResolver.query(
            if (mms) Mms.CONTENT_URI else Sms.CONTENT_URI, if (mms) mmsFields else smsFields,
            where, args, "date DESC, _id DESC"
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
        val uri = Telephony.Threads.CONTENT_URI.buildUpon().appendQueryParameter("simple", "true").build()
        val read = mutableMapOf<Long, Boolean>()
        context.contentResolver.query(uri, arrayOf("_id", "read"), null, null, "date DESC")?.use {
            while (read.size < limit && it.moveToNext()) read[it.getLong(0)] = it.getInt(1) == 1
        }
        MessageLedger.get(context).prune(context) { mms, id -> identity(context, mms, id) }
        val previews = read.keys.chunked(200).flatMap { ids ->
            page(context, ids, ids.size, true)
        }
        return conversations(previews.map { it.copy(read = it.read && read[it.threadId] != false) }, limit)
    }

    fun messages(context: Context, threadId: Long, limit: Int): List<LocalMessage> {
        if (limit <= 0 || !context.localAccess()) return emptyList()
        return page(context, listOf(threadId), limit, false).sortedByDescending { it.date }.take(limit).reversed()
    }

    private fun page(context: Context, ids: List<Long>, limit: Int, previews: Boolean): List<LocalMessage> {
        val result = mutableListOf<LocalMessage>()
        for (mms in listOf(false, true)) {
            val box = if (mms) "msg_box" else "type"
            val selection = "thread_id IN (${ids.joinToString { "?" }}) AND $box IN (1,2,4,5,6)" +
                if (mms) " AND m_type IN (128,130,132)" else ""
            val seen = mutableSetOf<Long>()
            rows(context, mms, selection, ids.map { it.toString() }.toTypedArray()).use {
                var remaining = limit
                while (remaining > 0 && it.moveToNext()) {
                    if (previews && !seen.add(it.number("thread_id"))) continue
                    result.add(it.message(context, mms))
                    remaining--
                }
            }
        }
        return result
    }

    private fun Cursor.message(context: Context, mms: Boolean): LocalMessage {
        val id = number("_id")
        val box = box(mms)
        val outgoing = box != 1
        val notification = mms && number("m_type").toInt() == PduHeaders.MESSAGE_TYPE_NOTIFICATION_IND
        val failed = box == 5 || notification && number("st").toInt() == DOWNLOAD_FAILED
        val pending = box == 4 || box == 6 || notification && !failed
        val cloud = MessageLedger.get(context).badge(key(mms, id), stamp(mms))
        val row = LocalMessage(id, mms, number("thread_id"), if (mms) "" else text("address"),
            if (mms) "" else text("body"), number("date") * if (mms) 1000 else 1, outgoing,
            number("read") == 1L, text("sub_id").toIntOrNull() ?: -1, cloud, failed, pending, emptyList())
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

    fun markRead(context: Context, threadId: Long) {
        if (!context.localAccess()) return
        for (uri in listOf(Sms.CONTENT_URI, Mms.CONTENT_URI)) {
            if (!context.localAccess()) return
            context.contentResolver.update(uri, contentValuesOf("read" to 1, "seen" to 1),
                "thread_id = ? AND (read = 0 OR seen = 0)", arrayOf(threadId.toString()))
        }
        MessageAlerts.clear(context, threadId)
    }

    internal fun insertSms(context: Context, sub: Int, sender: String, body: String, sent: Long, now: Long): Long {
        check(context.localAccess())
        val thread = Telephony.Threads.getOrCreateThreadId(context, sender)
        val values = contentValuesOf("address" to sender, "body" to body, "date" to now, "date_sent" to sent,
            "thread_id" to thread, "sub_id" to sub, "read" to 0, "seen" to 0, "type" to Sms.MESSAGE_TYPE_INBOX)
        return ContentUris.parseId(checkNotNull(context.contentResolver.insert(Sms.Inbox.CONTENT_URI, values)))
    }
}
