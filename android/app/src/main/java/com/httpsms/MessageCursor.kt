package com.httpsms

import android.content.ContentResolver
import android.content.ContentValues
import android.content.Context
import android.database.Cursor
import android.net.Uri
import android.os.Bundle
import android.provider.Telephony.Mms
import android.provider.Telephony.Sms
import com.google.android.mms.pdu_alt.PduHeaders

private val commonFields = arrayOf("_id", Sms.THREAD_ID, "date", "date_sent", "read", Sms.SUBSCRIPTION_ID)
private val smsFields = commonFields + arrayOf("type", Sms.ADDRESS, "body")
private val mmsFields = commonFields + arrayOf(Mms.MESSAGE_BOX,
    "m_type", "st", "tr_id", "ct_l", "m_id", "sub")

private fun Cursor.text(field: String) = getString(getColumnIndexOrThrow(field)).orEmpty()
internal fun Cursor.number(field: String) = getLong(getColumnIndexOrThrow(field))
private fun Cursor.box(mms: Boolean) = number(if (mms) Mms.MESSAGE_BOX else "type").toInt()

internal fun Cursor.stamp(mms: Boolean, update: ContentValues? = null): String {
    val fields = if (mms) mmsFields else smsFields
    // Folder, read state and delivery status can change while a callback is in flight.
    val data = fields.filterNot { it in listOf("read", "type", Mms.MESSAGE_BOX, "st") }
        .map { field ->
            val value = if (update != null && update.containsKey(field)) update.getAsString(field).orEmpty()
                else text(field)
            value.toByteArray()
        } + (box(mms) == 1).toString().toByteArray()
    return receipt(mms, number(Sms.SUBSCRIPTION_ID).toInt(), data)
}

internal fun rows(context: Context, mms: Boolean, where: String, args: Array<String>, limit: Int = 1): Cursor {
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

internal fun Cursor.message(context: Context, mms: Boolean): LocalMessage {
    val id = number("_id")
    val box = box(mms)
    val outgoing = box != 1
    val notification = mms && number("m_type").toInt() == PduHeaders.MESSAGE_TYPE_NOTIFICATION_IND
    val failed = box == 5 || notification && number("st").toInt() == MessageStore.DOWNLOAD_FAILED
    val pending = box == 4 || box == 6 || notification && !failed
    val ledger = MessageLedger.get(context)
    val stamp = stamp(mms)
    val cloud = ledger.badge(key(mms, id), stamp)
    val retryable = failed && if (outgoing) ledger.failedPhoneSend(mms, id, stamp)
        else notification && ledger.download(id)?.stamp == stamp
    val row = LocalMessage(id, mms, number(Sms.THREAD_ID), if (mms) "" else text(Sms.ADDRESS),
        if (mms) "" else text("body"), number("date") * if (mms) 1000 else 1, outgoing,
        number("read") == 1L, text(Sms.SUBSCRIPTION_ID).toIntOrNull() ?: -1, cloud, failed, pending,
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
        resolver.readParts(id, lines, pictures)
        if (lines.isEmpty() && pictures.isEmpty()) lines += text("sub").ifBlank { "Unsupported multimedia message" }
    }

    return row.copy(address = sender.orEmpty(), text = lines.joinToString("\n"), pictures = pictures,
        group = groupRecipients(outgoing, to, cc))
}

private fun ContentResolver.readParts(id: Long, lines: MutableList<String>, pictures: MutableList<Uri>) {
    query(Uri.parse("content://mms/$id/part"), arrayOf("_id", "ct", "text"), null, null, "seq ASC")?.use {
        while (it.moveToNext()) {
            val type = MmsParser.normalizeContentType(it.getString(1))
            when {
                type == "text/plain" -> it.getString(2)?.let(lines::add)
                type.startsWith("image/") -> pictures += Uri.parse("content://mms/part/${it.getLong(0)}")
                type != "application/smil" -> lines += "Unsupported attachment ($type)"
            }
        }
    }
}
