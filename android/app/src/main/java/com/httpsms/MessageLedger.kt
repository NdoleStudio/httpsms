package com.httpsms

import android.content.Context
import android.database.sqlite.SQLiteDatabase
import android.database.sqlite.SQLiteOpenHelper
import androidx.core.content.contentValuesOf

internal data class Download(
    val id: Long,
    val stamp: String,
    val token: String,
    val session: String?,
    val received: Long,
    val action: String? = "start"
) {
    fun matches(attempt: String, current: String?) = attempt == token && current == stamp
}

/** Only opaque identities, not phone numbers, URLs or message bodies. */
internal class MessageLedger private constructor(context: Context) :
    SQLiteOpenHelper(context, "message-ledger.db", null, 2) {
    companion object {
        private var instance: MessageLedger? = null

        @Synchronized
        fun get(context: Context) = instance ?: MessageLedger(context.applicationContext).also { instance = it }
    }

    override fun onCreate(db: SQLiteDatabase) {
        db.execSQL("CREATE TABLE origins (row_key TEXT PRIMARY KEY, stamp TEXT NOT NULL)")
        db.execSQL("CREATE TABLE deliveries (digest TEXT PRIMARY KEY, received INTEGER NOT NULL)")
        db.execSQL("CREATE INDEX expiry ON deliveries(received)")
        db.execSQL("CREATE TABLE downloads (id INTEGER PRIMARY KEY, stamp TEXT NOT NULL, token TEXT NOT NULL, session TEXT, received INTEGER NOT NULL, action TEXT)")
    }

    override fun onUpgrade(db: SQLiteDatabase, oldVersion: Int, newVersion: Int) {
        if (oldVersion < 2) db.execSQL("ALTER TABLE downloads ADD COLUMN action TEXT DEFAULT 'start'")
    }

    fun claim(digest: String, now: Long): Boolean {
        val db = writableDatabase
        db.delete("deliveries", "received < ?", arrayOf((now - Constants.PENDING_MMS_TTL_MS).toString()))
        val values = contentValuesOf("digest" to digest, "received" to now)
        return db.insertWithOnConflict("deliveries", null, values, SQLiteDatabase.CONFLICT_IGNORE) != -1L
    }

    fun badge(key: String, stamp: String): Boolean {
        val origin = readableDatabase.query("origins", arrayOf("stamp"), "row_key = ?", arrayOf(key),
            null, null, null).use { if (it.moveToFirst()) Origin(it.getString(0), true) else return false }
        if (origin.badge(stamp)) return true
        forget(key, origin.stamp)
        return false
    }

    fun remember(key: String, origin: Origin) {
        if (origin.cloud) writableDatabase.replaceOrThrow("origins", null,
            contentValuesOf("row_key" to key, "stamp" to origin.stamp))
    }

    private fun forget(key: String, stamp: String) {
        writableDatabase.delete("origins", "row_key = ? AND stamp = ?", arrayOf(key, stamp))
    }

    fun prune(context: Context, current: (Boolean, Long) -> String?) {
        // Rotate a small sample instead of scanning a user's history on every refresh.
        readableDatabase.query("origins", arrayOf("row_key", "stamp"), null, null, null, null,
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
                if (current(true, request.id) != request.stamp) IncomingMms.cleanup(context, request)
            }
        }
    }

    fun download(id: Long): Download? = readableDatabase.query("downloads",
        arrayOf("stamp", "token", "session", "received", "action"), "id = ?", arrayOf(id.toString()),
        null, null, null).use {
        if (it.moveToFirst()) Download(id, it.getString(0), it.getString(1), it.getString(2), it.getLong(3), it.getString(4))
        else null
    }

    fun save(download: Download) = with(download) {
        writableDatabase.replaceOrThrow("downloads", null, contentValuesOf(
            "id" to id, "stamp" to stamp, "token" to token, "session" to session, "received" to received,
            "action" to action
        ))
    }

    fun outstanding(): List<Download> = readableDatabase.query("downloads", arrayOf("id"),
        "action IS NOT NULL", null, null, null, "received ASC", "16").use {
        buildList { while (it.moveToNext()) download(it.getLong(0))?.let(::add) }
    }

    fun clearAction(request: Download) {
        writableDatabase.update("downloads", contentValuesOf("action" to null),
            "id = ? AND token = ? AND action = ?",
            arrayOf(request.id.toString(), request.token, checkNotNull(request.action)))
    }

    fun finish(download: Download) {
        writableDatabase.delete("downloads", "id = ? AND token = ?", arrayOf(download.id.toString(), download.token))
    }
}
