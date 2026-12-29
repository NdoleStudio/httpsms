package com.httpsms

import android.content.Context
import android.database.sqlite.SQLiteDatabase
import androidx.core.content.contentValuesOf

private const val SUB_ID = "sub_id"
private const val SENDS = "sends"
private const val TOKEN = "token"
private const val PREPARATION = "preparation"

internal fun MessageLedger.reserveSend(context: Context, record: SendRecord): Boolean {
    val now = System.currentTimeMillis()
    pruneSends(now, Settings.session(context)) { cutoff, protected ->
        writableDatabase.delete(SENDS, "created < ? AND (session IS NULL OR session <> ?)",
            arrayOf(cutoff.toString(), protected))
    }
    val ticket = record.ticket
    return writableDatabase.insertWithOnConflict(SENDS, null, contentValuesOf(
        TOKEN to record.token, "created" to now, "mms" to record.mms, "session" to ticket?.session,
        "api_id" to ticket?.id, "sim" to ticket?.sim, SUB_ID to ticket?.sub,
        "issued" to (ticket?.issued ?: 0L),
        "sent" to record.progress.sent, "delivery" to record.progress.delivery
    ), SQLiteDatabase.CONFLICT_IGNORE) != -1L
}

internal fun MessageLedger.send(token: String): SendRecord? = readableDatabase.query(SENDS,
    arrayOf("mms", "session", "api_id", "sim", SUB_ID, "provider_id", "stamp",
        "sent", "delivery", "sent_at", "delivery_at", "reason", "reported", "applied", "issued",
        PREPARATION, "prepared_at"),
    "token = ?", arrayOf(token), null, null, null).use {
    if (!it.moveToFirst()) return null
    val ticket = if (it.isNull(1)) null else SendTicket(it.getString(1), it.getString(2), it.getString(3),
        it.getInt(4), it.getLong(14))
    SendRecord(token, it.getInt(0) == 1, ticket,
        SendProgress(it.getString(7), it.getString(8), it.getLong(9), it.getLong(10), it.getString(11)),
        it.getLong(5), it.getString(6), it.getInt(12), it.getInt(13),
        if (it.isNull(15)) null else OutboxPreparation(it.getLong(16), it.getInt(4), it.getString(15)))
}

internal fun MessageLedger.prepare(token: String, preparation: OutboxPreparation) {
    check(writableDatabase.update(SENDS, contentValuesOf(
        PREPARATION to preparation.stamp, "prepared_at" to preparation.date, SUB_ID to preparation.sub
    ), "token = ? AND sent_at = 0", arrayOf(token)) == 1)
}

internal fun MessageLedger.releaseToCarrier(token: String) {
    check(writableDatabase.update(SENDS, contentValuesOf(PREPARATION to null),
        "token = ? AND sent_at = 0 AND provider_id >= 0 AND preparation IS NOT NULL", arrayOf(token)) == 1)
}

internal fun MessageLedger.interruptedSends(): List<String> = readableDatabase.query(SENDS, arrayOf(TOKEN),
    "preparation IS NOT NULL AND sent_at = 0 AND created <= ?",
    arrayOf((System.currentTimeMillis() - sendTimeout).toString()), null, null, "created", "32").use {
    buildList { while (it.moveToNext()) add(it.getString(0)) }
}

internal fun MessageLedger.bindSend(token: String, row: Long, stamp: String) {
    check(writableDatabase.update(SENDS, contentValuesOf("provider_id" to row, "stamp" to stamp),
        "token = ?", arrayOf(token)) == 1)
}

internal fun MessageLedger.failedPhoneSend(mms: Boolean, id: Long, stamp: String): Boolean =
    readableDatabase.query(SENDS, arrayOf(TOKEN),
        "provider_id = ? AND mms = ? AND stamp = ? AND session IS NULL AND sent LIKE '%-%' AND created >= ?",
        arrayOf(id.toString(), if (mms) "1" else "0", stamp,
            (System.currentTimeMillis() - Constants.PENDING_MMS_TTL_MS).toString()), null, null, null, "1")
        .use { it.moveToFirst() }
