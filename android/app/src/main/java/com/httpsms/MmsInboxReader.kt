package com.httpsms

import android.Manifest
import android.content.Context
import android.content.pm.PackageManager
import android.net.Uri
import android.provider.Telephony
import androidx.core.content.ContextCompat
import com.google.android.mms.pdu_alt.PduHeaders
import timber.log.Timber
import java.io.ByteArrayOutputStream

data class DownloadedMms(
    val id: Long,
    val from: String,
    val content: String,
    val attachments: List<MmsAttachmentData>
)

object MmsInboxReader {
    private const val MAX_CANDIDATES_TO_SCAN = 20
    private val MMS_PART_CONTENT_URI: Uri = Uri.parse("content://mms/part")

    fun hasReadSmsPermission(context: Context): Boolean {
        return ContextCompat.checkSelfPermission(context, Manifest.permission.READ_SMS) == PackageManager.PERMISSION_GRANTED
    }

    fun getLatestInboxMmsId(context: Context): Long {
        if (!hasReadSmsPermission(context)) {
            Timber.w("READ_SMS permission not granted; cannot snapshot latest MMS inbox ID")
            return -1L
        }

        val projection = arrayOf(Telephony.Mms._ID)
        val selection = "${Telephony.Mms.MESSAGE_TYPE} = ?"
        val selectionArgs = arrayOf(PduHeaders.MESSAGE_TYPE_RETRIEVE_CONF.toString())

        return try {
            context.contentResolver.query(
                Telephony.Mms.Inbox.CONTENT_URI,
                projection,
                selection,
                selectionArgs,
                "${Telephony.Mms._ID} DESC"
            )?.use { cursor ->
                if (cursor.moveToFirst()) cursor.getLong(0) else -1L
            } ?: -1L
        } catch (e: Exception) {
            Timber.e(e, "Failed to query latest MMS inbox ID")
            -1L
        }
    }

    private val inFlightMmsIds = mutableSetOf<Long>()

    @Synchronized
    fun getUnavailableMmsIds(context: Context): Set<Long> {
        return Settings.getProcessedMmsIds(context) + inFlightMmsIds
    }

    @Synchronized
    fun tryClaimMmsId(context: Context, mmsId: Long): Boolean {
        if (mmsId in inFlightMmsIds || mmsId in Settings.getProcessedMmsIds(context)) {
            return false
        }
        inFlightMmsIds.add(mmsId)
        return true
    }

    @Synchronized
    fun releaseMmsId(context: Context, mmsId: Long, markProcessed: Boolean) {
        if (markProcessed) {
            Settings.markMmsProcessed(context, mmsId)
        }
        inFlightMmsIds.remove(mmsId)
    }

    fun findDownloadedMms(
        context: Context,
        transactionId: String,
        contentLocation: String,
        expectedFrom: String,
        maxExistingMmsId: Long,
        receivedAtMillis: Long,
        processedIds: Set<Long>
    ): DownloadedMms? {
        if (!hasReadSmsPermission(context)) {
            Timber.w("READ_SMS permission not granted; cannot query MMS inbox")
            return null
        }

        val candidates = queryRecentInboxCandidates(context, processedIds)
        if (candidates.isEmpty()) {
            return null
        }

        val matched = MmsParser.selectMatchingCandidate(
            candidates = candidates,
            transactionId = transactionId,
            contentLocation = contentLocation,
            expectedFrom = expectedFrom,
            maxExistingMmsId = maxExistingMmsId,
            receivedAtMillis = receivedAtMillis,
            processedIds = processedIds
        ) ?: return null

        val parts = readMmsParts(context, matched.id)
        val extracted = MmsParser.extractContentAndAttachments(parts)
        if (extracted.content.isEmpty() && extracted.attachments.isEmpty()) {
            Timber.d("Matched MMS [${matched.id}] has no text or supported attachments yet; waiting for parts")
            return null
        }

        val from = MmsParser.resolveSenderAddress(matched.from, expectedFrom)
        return DownloadedMms(
            id = matched.id,
            from = from,
            content = extracted.content,
            attachments = extracted.attachments
        )
    }

    private fun queryRecentInboxCandidates(context: Context, excludedIds: Set<Long>): List<MmsInboxCandidate> {
        val projection = arrayOf(
            Telephony.Mms._ID,
            Telephony.Mms.TRANSACTION_ID,
            Telephony.Mms.CONTENT_LOCATION,
            Telephony.Mms.DATE
        )
        val selection = "${Telephony.Mms.MESSAGE_TYPE} = ?"
        val selectionArgs = arrayOf(PduHeaders.MESSAGE_TYPE_RETRIEVE_CONF.toString())

        val results = mutableListOf<MmsInboxCandidate>()
        try {
            context.contentResolver.query(
                Telephony.Mms.Inbox.CONTENT_URI,
                projection,
                selection,
                selectionArgs,
                "${Telephony.Mms._ID} DESC"
            )?.use { cursor ->
                val idIdx = cursor.getColumnIndex(Telephony.Mms._ID)
                val trIdIdx = cursor.getColumnIndex(Telephony.Mms.TRANSACTION_ID)
                val ctLocIdx = cursor.getColumnIndex(Telephony.Mms.CONTENT_LOCATION)
                val dateIdx = cursor.getColumnIndex(Telephony.Mms.DATE)

                var scanned = 0
                while (cursor.moveToNext() && scanned < MAX_CANDIDATES_TO_SCAN) {
                    scanned++
                    val mmsId = if (idIdx >= 0) cursor.getLong(idIdx) else continue
                    if (mmsId in excludedIds) {
                        continue
                    }
                    val trId = if (trIdIdx >= 0) cursor.getString(trIdIdx) else null
                    val ctLoc = if (ctLocIdx >= 0) cursor.getString(ctLocIdx) else null
                    val dateSec = if (dateIdx >= 0) cursor.getLong(dateIdx) else 0L
                    val from = readSenderAddress(context, mmsId)

                    results.add(
                        MmsInboxCandidate(
                            id = mmsId,
                            transactionId = trId,
                            contentLocation = ctLoc,
                            dateSeconds = dateSec,
                            from = from
                        )
                    )
                }
            }
        } catch (e: Exception) {
            Timber.e(e, "Failed to query MMS inbox candidates")
        }

        return results
    }

    private fun readSenderAddress(context: Context, mmsId: Long): String? {
        val addrUri = Telephony.Mms.CONTENT_URI.buildUpon()
            .appendPath(mmsId.toString())
            .appendPath("addr")
            .build()
        val projection = arrayOf(Telephony.Mms.Addr.ADDRESS)
        val selection = "${Telephony.Mms.Addr.TYPE} = ?"
        val selectionArgs = arrayOf(PduHeaders.FROM.toString())

        return try {
            context.contentResolver.query(
                addrUri,
                projection,
                selection,
                selectionArgs,
                null
            )?.use { cursor ->
                while (cursor.moveToNext()) {
                    val addr = MmsParser.cleanAddress(cursor.getString(0))
                    if (addr.isNotBlank()) {
                        return@use addr
                    }
                }
                null
            }
        } catch (e: Exception) {
            Timber.w(e, "Failed to read sender address for MMS [$mmsId]")
            null
        }
    }

    private fun readMmsParts(context: Context, mmsId: Long): List<MmsPartInput> {
        val projection = arrayOf(
            Telephony.Mms.Part._ID,
            Telephony.Mms.Part.CONTENT_TYPE,
            Telephony.Mms.Part.TEXT,
            Telephony.Mms.Part._DATA,
            Telephony.Mms.Part.CHARSET,
            Telephony.Mms.Part.NAME,
            Telephony.Mms.Part.FILENAME,
            Telephony.Mms.Part.CONTENT_LOCATION,
            Telephony.Mms.Part.CONTENT_ID
        )
        val selection = "${Telephony.Mms.Part.MSG_ID} = ?"
        val selectionArgs = arrayOf(mmsId.toString())

        val parts = mutableListOf<MmsPartInput>()
        try {
            context.contentResolver.query(
                MMS_PART_CONTENT_URI,
                projection,
                selection,
                selectionArgs,
                null
            )?.use { cursor ->
                val idIdx = cursor.getColumnIndex(Telephony.Mms.Part._ID)
                val ctIdx = cursor.getColumnIndex(Telephony.Mms.Part.CONTENT_TYPE)
                val textIdx = cursor.getColumnIndex(Telephony.Mms.Part.TEXT)
                val dataIdx = cursor.getColumnIndex(Telephony.Mms.Part._DATA)
                val charsetIdx = cursor.getColumnIndex(Telephony.Mms.Part.CHARSET)
                val nameIdx = cursor.getColumnIndex(Telephony.Mms.Part.NAME)
                val fnIdx = cursor.getColumnIndex(Telephony.Mms.Part.FILENAME)
                val clIdx = cursor.getColumnIndex(Telephony.Mms.Part.CONTENT_LOCATION)
                val cidIdx = cursor.getColumnIndex(Telephony.Mms.Part.CONTENT_ID)

                while (cursor.moveToNext()) {
                    val partId = if (idIdx >= 0) cursor.getString(idIdx) else continue
                    val rawContentType = if (ctIdx >= 0) cursor.getString(ctIdx) else null
                    val normalizedCt = MmsParser.normalizeContentType(rawContentType)
                    val text = if (textIdx >= 0) cursor.getString(textIdx) else null
                    val dataPath = if (dataIdx >= 0) cursor.getString(dataIdx) else null
                    val charset = if (charsetIdx >= 0) cursor.getString(charsetIdx)?.toIntOrNull() ?: 0 else 0
                    val name = if (nameIdx >= 0) cursor.getString(nameIdx) else null
                    val fileName = if (fnIdx >= 0) cursor.getString(fnIdx) else null
                    val contentLocation = if (clIdx >= 0) cursor.getString(clIdx) else null
                    val contentId = if (cidIdx >= 0) cursor.getString(cidIdx) else null

                    val shouldReadStream = dataPath != null && (normalizedCt == "text/plain" || MmsParser.isAllowedAttachmentType(normalizedCt))
                    val bytes = if (shouldReadStream) {
                        readPartBytesWithLimit(context, partId, Constants.MAX_MMS_ATTACHMENT_SIZE)
                    } else {
                        null
                    }

                    parts.add(
                        MmsPartInput(
                            contentType = rawContentType,
                            text = text,
                            data = bytes,
                            charset = charset,
                            name = name,
                            fileName = fileName,
                            contentLocation = contentLocation,
                            contentId = contentId
                        )
                    )
                }
            }
        } catch (e: Exception) {
            Timber.e(e, "Failed to read parts for MMS [$mmsId]")
        }

        return parts
    }

    private fun readPartBytesWithLimit(context: Context, partId: String, maxBytes: Long): ByteArray? {
        val partUri = Uri.withAppendedPath(MMS_PART_CONTENT_URI, partId)
        return try {
            context.contentResolver.openInputStream(partUri)?.use { input ->
                val out = ByteArrayOutputStream()
                val buffer = ByteArray(8192)
                var total = 0L
                var read = input.read(buffer)
                while (read >= 0) {
                    total += read
                    if (total > maxBytes) {
                        Timber.w("MMS part [$partId] exceeds maximum size [$maxBytes] bytes; skipping")
                        return null
                    }
                    out.write(buffer, 0, read)
                    read = input.read(buffer)
                }
                out.toByteArray()
            }
        } catch (e: Exception) {
            Timber.w(e, "Failed to read binary data for MMS part [$partId]")
            null
        }
    }
}
