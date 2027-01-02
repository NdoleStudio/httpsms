package com.httpsms

import android.content.Context
import androidx.core.content.contentValuesOf

private const val STAMP = "stamp"
private const val ORIGINS = "origins"

internal fun MessageLedger.badge(key: String, stamp: String): Boolean {
    val origin = readableDatabase.query(ORIGINS, arrayOf(STAMP), "row_key = ?", arrayOf(key),
        null, null, null).use { if (it.moveToFirst()) Origin(it.getString(0), true) else return false }
    if (origin.badge(stamp)) return true
    forget(key, origin.stamp)
    return false
}

internal fun MessageLedger.remember(key: String, origin: Origin) {
    if (origin.cloud) writableDatabase.replaceOrThrow(ORIGINS, null,
        contentValuesOf("row_key" to key, STAMP to origin.stamp))
}

private fun MessageLedger.forget(key: String, stamp: String) {
    writableDatabase.delete(ORIGINS, "row_key = ? AND stamp = ?", arrayOf(key, stamp))
}

internal fun MessageLedger.prune(context: Context, current: (Boolean, Long) -> String?) {
    // Rotate a small sample instead of scanning a user's history on every refresh.
    readableDatabase.query(ORIGINS, arrayOf("row_key", STAMP), null, null, null, null,
        "random()", "8").use {
        while (it.moveToNext()) {
            val key = it.getString(0)
            val stamp = it.getString(1)
            if (current(key.startsWith("mms:"), key.substringAfter(':').toLong()) != stamp) forget(key, stamp)
        }
    }
    readableDatabase.query("downloads", arrayOf("id"), null, null, null, null,
        "random()", "8").use {
        while (it.moveToNext()) {
            val request = download(it.getLong(0)) ?: continue
            val stamp = current(true, request.id)
            if (stamp != request.stamp && !request.completed(stamp)) IncomingMms.cleanup(context, request)
        }
    }
}
