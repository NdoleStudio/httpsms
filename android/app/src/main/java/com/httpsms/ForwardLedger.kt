package com.httpsms

import android.database.sqlite.SQLiteDatabase
import androidx.core.content.contentValuesOf

private const val FORWARDS = "forwards"
private const val RECEIVED = "received"

internal fun MessageLedger.stageForward(request: PendingForward) = with(request) {
    writableDatabase.insertWithOnConflict(FORWARDS, null, contentValuesOf(
        "stamp" to stamp, "session" to ticket.session, "sub_id" to ticket.sub,
        "observer" to ticket.observer, RECEIVED to received, "mms" to mms, "provider_id" to id
    ), SQLiteDatabase.CONFLICT_REPLACE)
}

internal fun MessageLedger.reserveObserver(digest: String, receipt: DeliveryReceipt, request: PendingForward): Boolean {
    val db = writableDatabase
    db.beginTransaction()
    try {
        if (reserve(digest, receipt) != null) return false
        check(stageForward(request) != -1L)
        db.setTransactionSuccessful()
        return true
    } finally {
        db.endTransaction()
    }
}

internal fun MessageLedger.pendingForwards(): List<PendingForward> = readableDatabase.query(FORWARDS,
    arrayOf("session", "sub_id", "observer", RECEIVED, "mms", "provider_id", "stamp"),
    null, null, null, null, RECEIVED, "64").use { rows ->
    buildList {
        while (rows.moveToNext()) {
            val ticket = ForwardTicket(rows.getString(0), rows.getInt(1), rows.getInt(2) == 1)
            add(PendingForward(ticket, rows.getLong(3), rows.getInt(4) == 1, rows.getLong(5), rows.getString(6)))
        }
    }
}

internal fun MessageLedger.clearForward(request: PendingForward) {
    writableDatabase.delete(FORWARDS, "stamp = ? AND session = ?",
        arrayOf(request.stamp, request.ticket.session))
}
