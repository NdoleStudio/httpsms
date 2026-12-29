package com.httpsms

import androidx.core.content.contentValuesOf

private const val SENDS = "sends"

internal fun MessageLedger.saveProgress(token: String, state: SendProgress) {
    check(writableDatabase.update(SENDS, contentValuesOf(
        "sent" to state.sent, "delivery" to state.delivery, "sent_at" to state.sentAt,
        "delivery_at" to state.deliveryAt, "reason" to state.reason
    ), "token = ?", arrayOf(token)) == 1)
}

internal fun MessageLedger.applied(token: String, count: Int) {
    writableDatabase.update(SENDS, contentValuesOf("applied" to count), "token = ?", arrayOf(token))
}

internal fun MessageLedger.reported(token: String, count: Int) {
    writableDatabase.update(SENDS, contentValuesOf("reported" to count), "token = ? AND reported < ?",
        arrayOf(token, count.toString()))
}

internal fun MessageLedger.pendingUpdates(): List<String> = readableDatabase.query(SENDS, arrayOf("token"),
    "stamp IS NOT NULL AND sent_at > 0 AND (applied = 0 OR (delivery_at > 0 AND applied = 1 AND reason IS NULL))",
    null, null, null, "created", "32").use {
    buildList { while (it.moveToNext()) add(it.getString(0)) }
}

internal fun MessageLedger.pendingReports(session: String): List<SendRecord> = readableDatabase.query(SENDS, arrayOf("token"),
    "session = ? AND sent_at > 0 AND (reported = 0 OR (reported = 1 AND delivery_at > 0 AND reason IS NULL))",
    arrayOf(session), null, null, "created").use {
    buildList { while (it.moveToNext()) send(it.getString(0))?.let(::add) }
}
