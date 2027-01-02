package com.httpsms

import android.content.Context
import android.database.sqlite.SQLiteDatabase
import android.database.sqlite.SQLiteOpenHelper
import androidx.core.content.contentValuesOf

private const val SESSION = "session"
private const val NEEDS_INSERT = "needs_insert"
private const val DELIVERIES = "deliveries"

internal data class DeliveryReceipt(val received: Long, val needsInsert: Boolean, val session: String?)

internal interface ReceiptBook {
    /** Reserves the first receipt, returning the previous one only on redelivery. */
    fun reserve(digest: String, fresh: DeliveryReceipt): DeliveryReceipt?
    fun inserted(digest: String)
}

internal data class Download(
    val id: Long,
    val stamp: String,
    val token: String,
    val session: String?,
    val received: Long,
    val action: String? = "start",
    val manual: Boolean = false,
    val completion: String? = null
) {
    fun matches(attempt: String, current: String?) = attempt == token && current == stamp
    fun completed(current: String?) = completion != null && current == completion
}

/** Only opaque identities, not phone numbers, URLs or message bodies. */
internal class MessageLedger private constructor(context: Context) :
    SQLiteOpenHelper(context, "message-ledger.db", null, 6), ReceiptBook {
    companion object {
        private var instance: MessageLedger? = null

        @Synchronized
        fun get(context: Context) = instance ?: MessageLedger(context.applicationContext).also { instance = it }
    }

    override fun onCreate(db: SQLiteDatabase) {
        db.execSQL("CREATE TABLE origins (row_key TEXT PRIMARY KEY, stamp TEXT NOT NULL)")
        db.execSQL("CREATE TABLE deliveries (digest TEXT PRIMARY KEY, received INTEGER NOT NULL, needs_insert INTEGER NOT NULL DEFAULT 0, session TEXT)")
        db.execSQL("CREATE INDEX expiry ON deliveries(received)")
        db.execSQL("CREATE TABLE downloads (id INTEGER PRIMARY KEY, stamp TEXT NOT NULL, token TEXT NOT NULL, session TEXT, received INTEGER NOT NULL, action TEXT, manual INTEGER NOT NULL DEFAULT 0, completion TEXT)")
        createSends(db)
        createForwards(db)
    }

    override fun onUpgrade(db: SQLiteDatabase, oldVersion: Int, newVersion: Int) {
        if (oldVersion < 2) db.execSQL("ALTER TABLE downloads ADD COLUMN action TEXT DEFAULT 'start'")
        if (oldVersion < 3) {
            db.execSQL("ALTER TABLE deliveries ADD COLUMN needs_insert INTEGER NOT NULL DEFAULT 0")
            db.execSQL("ALTER TABLE deliveries ADD COLUMN session TEXT")
        }
        if (oldVersion < 4) createSends(db)
        if (oldVersion == 4) {
            db.execSQL("ALTER TABLE sends ADD COLUMN issued INTEGER NOT NULL DEFAULT 0")
            db.execSQL("UPDATE sends SET issued = created")
        }
        if (oldVersion < 5) db.execSQL("ALTER TABLE downloads ADD COLUMN manual INTEGER NOT NULL DEFAULT 0")
        if (oldVersion < 6) {
            createForwards(db)
            db.execSQL("ALTER TABLE downloads ADD COLUMN completion TEXT")
            if (oldVersion >= 4) {
                db.execSQL("ALTER TABLE sends ADD COLUMN preparation TEXT")
                db.execSQL("ALTER TABLE sends ADD COLUMN prepared_at INTEGER")
            }
        }
    }

    private fun createForwards(db: SQLiteDatabase) {
        db.execSQL("""CREATE TABLE forwards (
            stamp TEXT PRIMARY KEY, session TEXT NOT NULL, sub_id INTEGER NOT NULL,
            observer INTEGER NOT NULL, received INTEGER NOT NULL, mms INTEGER NOT NULL,
            provider_id INTEGER NOT NULL)""")
    }

    private fun createSends(db: SQLiteDatabase) {
        db.execSQL("""CREATE TABLE sends (
            token TEXT PRIMARY KEY, created INTEGER NOT NULL, mms INTEGER NOT NULL,
            session TEXT, api_id TEXT, sim TEXT, sub_id INTEGER, issued INTEGER NOT NULL DEFAULT 0,
            provider_id INTEGER NOT NULL DEFAULT -1, stamp TEXT, preparation TEXT, prepared_at INTEGER,
            sent TEXT NOT NULL, delivery TEXT NOT NULL, sent_at INTEGER NOT NULL DEFAULT 0,
            delivery_at INTEGER NOT NULL DEFAULT 0, reason TEXT,
            reported INTEGER NOT NULL DEFAULT 0, applied INTEGER NOT NULL DEFAULT 0,
            UNIQUE(session, api_id))""")
        db.execSQL("CREATE INDEX send_expiry ON sends(created)")
    }

    override fun reserve(digest: String, fresh: DeliveryReceipt): DeliveryReceipt? {
        val db = writableDatabase
        db.delete(DELIVERIES, "needs_insert = 0 AND received < ?", arrayOf((fresh.received - Constants.PENDING_MMS_TTL_MS).toString()))
        val values = contentValuesOf("digest" to digest, "received" to fresh.received,
            NEEDS_INSERT to fresh.needsInsert, SESSION to fresh.session)
        if (db.insertWithOnConflict(DELIVERIES, null, values, SQLiteDatabase.CONFLICT_IGNORE) != -1L) return null
        return db.query(DELIVERIES, arrayOf("received", NEEDS_INSERT, SESSION), "digest = ?",
            arrayOf(digest), null, null, null).use {
            check(it.moveToFirst())
            DeliveryReceipt(it.getLong(0), it.getInt(1) == 1, it.getString(2))
        }
    }

    override fun inserted(digest: String) {
        writableDatabase.update(DELIVERIES, contentValuesOf(NEEDS_INSERT to 0, SESSION to null),
            "digest = ?", arrayOf(digest))
    }

    fun register(digest: String, request: Download) {
        val db = writableDatabase
        db.beginTransaction()
        try {
            save(request)
            inserted(digest)
            db.setTransactionSuccessful()
        } finally {
            db.endTransaction()
        }
    }
}
