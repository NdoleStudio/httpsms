package com.httpsms

import android.content.Context
import android.database.sqlite.SQLiteDatabase
import android.database.sqlite.SQLiteOpenHelper
import androidx.core.content.contentValuesOf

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

    fun stageForward(request: PendingForward) = with(request) {
        writableDatabase.insertWithOnConflict("forwards", null, contentValuesOf(
            "stamp" to stamp, "session" to ticket.session, "sub_id" to ticket.sub,
            "observer" to ticket.observer, "received" to received, "mms" to mms, "provider_id" to id
        ), SQLiteDatabase.CONFLICT_REPLACE)
    }

    fun reserveObserver(digest: String, receipt: DeliveryReceipt, request: PendingForward): Boolean {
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

    fun pendingForwards(): List<PendingForward> = readableDatabase.query("forwards",
        arrayOf("session", "sub_id", "observer", "received", "mms", "provider_id", "stamp"),
        null, null, null, null, "received", "64").use { rows ->
        buildList {
            while (rows.moveToNext()) {
                val ticket = ForwardTicket(rows.getString(0), rows.getInt(1), rows.getInt(2) == 1)
                add(PendingForward(ticket, rows.getLong(3), rows.getInt(4) == 1, rows.getLong(5), rows.getString(6)))
            }
        }
    }

    fun clearForward(request: PendingForward) {
        writableDatabase.delete("forwards", "stamp = ? AND session = ?",
            arrayOf(request.stamp, request.ticket.session))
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

    fun reserveSend(context: Context, record: SendRecord): Boolean {
        val now = System.currentTimeMillis()
        pruneSends(now, Settings.session(context)) { cutoff, protected ->
            writableDatabase.delete("sends", "created < ? AND (session IS NULL OR session <> ?)",
                arrayOf(cutoff.toString(), protected))
        }
        val ticket = record.ticket
        return writableDatabase.insertWithOnConflict("sends", null, contentValuesOf(
            "token" to record.token, "created" to now, "mms" to record.mms, "session" to ticket?.session,
            "api_id" to ticket?.id, "sim" to ticket?.sim, "sub_id" to ticket?.sub,
            "issued" to (ticket?.issued ?: 0L),
            "sent" to record.progress.sent, "delivery" to record.progress.delivery
        ), SQLiteDatabase.CONFLICT_IGNORE) != -1L
    }

    fun send(token: String): SendRecord? = readableDatabase.query("sends",
        arrayOf("mms", "session", "api_id", "sim", "sub_id", "provider_id", "stamp",
            "sent", "delivery", "sent_at", "delivery_at", "reason", "reported", "applied", "issued",
            "preparation", "prepared_at"),
        "token = ?", arrayOf(token), null, null, null).use {
        if (!it.moveToFirst()) return null
        val ticket = if (it.isNull(1)) null else SendTicket(it.getString(1), it.getString(2), it.getString(3),
            it.getInt(4), it.getLong(14))
        SendRecord(token, it.getInt(0) == 1, ticket,
            SendProgress(it.getString(7), it.getString(8), it.getLong(9), it.getLong(10), it.getString(11)),
            it.getLong(5), it.getString(6), it.getInt(12), it.getInt(13),
            if (it.isNull(15)) null else OutboxPreparation(it.getLong(16), it.getInt(4), it.getString(15)))
    }

    fun prepare(token: String, preparation: OutboxPreparation) {
        check(writableDatabase.update("sends", contentValuesOf(
            "preparation" to preparation.stamp, "prepared_at" to preparation.date, "sub_id" to preparation.sub
        ), "token = ? AND sent_at = 0", arrayOf(token)) == 1)
    }

    fun releaseToCarrier(token: String) {
        check(writableDatabase.update("sends", contentValuesOf("preparation" to null),
            "token = ? AND sent_at = 0 AND provider_id >= 0 AND preparation IS NOT NULL", arrayOf(token)) == 1)
    }

    fun interruptedSends(): List<String> = readableDatabase.query("sends", arrayOf("token"),
        "preparation IS NOT NULL AND sent_at = 0 AND created <= ?",
        arrayOf((System.currentTimeMillis() - sendTimeout).toString()), null, null, "created", "32").use {
        buildList { while (it.moveToNext()) add(it.getString(0)) }
    }

    fun bindSend(token: String, row: Long, stamp: String) {
        check(writableDatabase.update("sends", contentValuesOf("provider_id" to row, "stamp" to stamp),
            "token = ?", arrayOf(token)) == 1)
    }

    fun failedPhoneSend(mms: Boolean, id: Long, stamp: String): Boolean =
        readableDatabase.query("sends", arrayOf("token"),
            "provider_id = ? AND mms = ? AND stamp = ? AND session IS NULL AND sent LIKE '%-%' AND created >= ?",
            arrayOf(id.toString(), if (mms) "1" else "0", stamp,
                (System.currentTimeMillis() - Constants.PENDING_MMS_TTL_MS).toString()), null, null, null, "1")
            .use { it.moveToFirst() }

    fun saveProgress(token: String, state: SendProgress) {
        check(writableDatabase.update("sends", contentValuesOf(
            "sent" to state.sent, "delivery" to state.delivery, "sent_at" to state.sentAt,
            "delivery_at" to state.deliveryAt, "reason" to state.reason
        ), "token = ?", arrayOf(token)) == 1)
    }

    fun applied(token: String, count: Int) {
        writableDatabase.update("sends", contentValuesOf("applied" to count), "token = ?", arrayOf(token))
    }

    fun reported(token: String, count: Int) {
        writableDatabase.update("sends", contentValuesOf("reported" to count), "token = ? AND reported < ?",
            arrayOf(token, count.toString()))
    }

    fun pendingUpdates(): List<String> = readableDatabase.query("sends", arrayOf("token"),
        "stamp IS NOT NULL AND sent_at > 0 AND (applied = 0 OR (delivery_at > 0 AND applied = 1 AND reason IS NULL))",
        null, null, null, "created", "32").use {
        buildList { while (it.moveToNext()) add(it.getString(0)) }
    }

    fun pendingReports(session: String): List<SendRecord> = readableDatabase.query("sends", arrayOf("token"),
        "session = ? AND sent_at > 0 AND (reported = 0 OR (reported = 1 AND delivery_at > 0 AND reason IS NULL))",
        arrayOf(session), null, null, "created").use {
        buildList { while (it.moveToNext()) send(it.getString(0))?.let(::add) }
    }

    override fun reserve(digest: String, fresh: DeliveryReceipt): DeliveryReceipt? {
        val db = writableDatabase
        db.delete("deliveries", "needs_insert = 0 AND received < ?", arrayOf((fresh.received - Constants.PENDING_MMS_TTL_MS).toString()))
        val values = contentValuesOf("digest" to digest, "received" to fresh.received,
            "needs_insert" to fresh.needsInsert, "session" to fresh.session)
        if (db.insertWithOnConflict("deliveries", null, values, SQLiteDatabase.CONFLICT_IGNORE) != -1L) return null
        return db.query("deliveries", arrayOf("received", "needs_insert", "session"), "digest = ?",
            arrayOf(digest), null, null, null).use {
            check(it.moveToFirst())
            DeliveryReceipt(it.getLong(0), it.getInt(1) == 1, it.getString(2))
        }
    }

    override fun inserted(digest: String) {
        writableDatabase.update("deliveries", contentValuesOf("needs_insert" to 0, "session" to null),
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
                val stamp = current(true, request.id)
                if (stamp != request.stamp && !request.completed(stamp)) IncomingMms.cleanup(context, request)
            }
        }
    }

    fun download(id: Long): Download? = readableDatabase.query("downloads",
        arrayOf("stamp", "token", "session", "received", "action", "manual", "completion"), "id = ?", arrayOf(id.toString()),
        null, null, null).use {
        if (it.moveToFirst()) Download(id, it.getString(0), it.getString(1), it.getString(2), it.getLong(3),
            it.getString(4), it.getInt(5) == 1, it.getString(6))
        else null
    }

    fun save(download: Download) = with(download) {
        writableDatabase.replaceOrThrow("downloads", null, contentValuesOf(
            "id" to id, "stamp" to stamp, "token" to token, "session" to session, "received" to received,
            "action" to action, "manual" to manual, "completion" to completion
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
