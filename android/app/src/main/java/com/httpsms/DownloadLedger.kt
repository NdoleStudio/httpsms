package com.httpsms

import androidx.core.content.contentValuesOf

private const val DOWNLOADS = "downloads"
private const val ACTION = "action"

internal fun MessageLedger.download(id: Long): Download? = readableDatabase.query(DOWNLOADS,
    arrayOf("stamp", "token", "session", "received", ACTION, "manual", "completion"), "id = ?", arrayOf(id.toString()),
    null, null, null).use {
    if (it.moveToFirst()) Download(id, it.getString(0), it.getString(1), it.getString(2), it.getLong(3),
        it.getString(4), it.getInt(5) == 1, it.getString(6))
    else null
}

internal fun MessageLedger.save(download: Download) = with(download) {
    writableDatabase.replaceOrThrow(DOWNLOADS, null, contentValuesOf(
        "id" to id, "stamp" to stamp, "token" to token, "session" to session, "received" to received,
        ACTION to action, "manual" to manual, "completion" to completion
    ))
}

internal fun MessageLedger.outstanding(): List<Download> = readableDatabase.query(DOWNLOADS, arrayOf("id"),
    "action IS NOT NULL", null, null, null, "received ASC", "16").use {
    buildList { while (it.moveToNext()) download(it.getLong(0))?.let(::add) }
}

internal fun MessageLedger.clearAction(request: Download) {
    writableDatabase.update(DOWNLOADS, contentValuesOf(ACTION to null),
        "id = ? AND token = ? AND action = ?",
        arrayOf(request.id.toString(), request.token, checkNotNull(request.action)))
}

internal fun MessageLedger.finish(download: Download) {
    writableDatabase.delete(DOWNLOADS, "id = ? AND token = ?", arrayOf(download.id.toString(), download.token))
}
