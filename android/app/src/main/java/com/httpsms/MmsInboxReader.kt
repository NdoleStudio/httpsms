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

sealed class MmsLookupResult {
    data class Found(val mms: DownloadedMms) : MmsLookupResult()
    object NotReady : MmsLookupResult()
    object ReadError : MmsLookupResult()
}

private sealed class PartReadResult {
    data class Success(val bytes: ByteArray) : PartReadResult()
    object Oversized : PartReadResult()
    object ReadError : PartReadResult()
}

private data class PartsQueryResult(
    val parts: List<MmsPartInput>,
    val queryFailed: Boolean
)

object MmsInboxReader {
    private const val MAX_CANDIDATES_TO_SCAN = 20
    private const val FALLBACK_DATE_SKEW_SECONDS = 120L
    private val MMS_PART_CONTENT_URI: Uri = Uri.parse("content://mms/part")

    fun hasReadSmsPermission(context: Context): Boolean {
        return ContextCompat.checkSelfPermission(context, Manifest.permission.READ_SMS) == PackageManager.PERMISSION_GRANTED
    }

    fun getLatestInboxMmsId(context: Context, subscriptionId: Int = -1): Long {
        if (!hasReadSmsPermission(context)) {
            Timber.w("READ_SMS permission not granted; cannot snapshot latest MMS inbox ID")
            return -1L
        }

        val projection = arrayOf(Telephony.Mms._ID)
        val (selection, selectionArgs) = buildBaseSelection(subscriptionId)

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
        expectedSubscriptionId: Int,
        maxExistingMmsId: Long,
        receivedAtMillis: Long,
        processedIds: Set<Long>
    ): MmsLookupResult {
        if (!hasReadSmsPermission(context)) {
            Timber.w("READ_SMS permission not granted; cannot query MMS inbox")
            return MmsLookupResult.NotReady
        }

        val matched = findMatchingCandidate(
            context = context,
            transactionId = transactionId,
            contentLocation = contentLocation,
            expectedFrom = expectedFrom,
            expectedSubscriptionId = expectedSubscriptionId,
            maxExistingMmsId = maxExistingMmsId,
            receivedAtMillis = receivedAtMillis,
            excludedIds = processedIds
        ) ?: return MmsLookupResult.NotReady

        val partsQuery = readMmsParts(context, matched.id)
        if (partsQuery.queryFailed) {
            Timber.w("Transient error querying parts for MMS [${matched.id}]; will retry")
            return MmsLookupResult.ReadError
        }

        val extracted = MmsParser.extractContentAndAttachments(partsQuery.parts)
        if (extracted.hasReadError) {
            Timber.w("Transient I/O error reading one or more parts for MMS [${matched.id}]; will retry")
            return MmsLookupResult.ReadError
        }

        if (extracted.content.isEmpty() && extracted.attachments.isEmpty()) {
            Timber.d("Matched MMS [${matched.id}] has no text or supported attachments yet; waiting for parts")
            return MmsLookupResult.NotReady
        }

        val from = MmsParser.resolveSenderAddress(matched.from, expectedFrom)
        return MmsLookupResult.Found(
            DownloadedMms(
                id = matched.id,
                from = from,
                content = extracted.content,
                attachments = extracted.attachments
            )
        )
    }

    private fun findMatchingCandidate(
        context: Context,
        transactionId: String,
        contentLocation: String,
        expectedFrom: String,
        expectedSubscriptionId: Int,
        maxExistingMmsId: Long,
        receivedAtMillis: Long,
        excludedIds: Set<Long>
    ): MmsInboxCandidate? {
        if (transactionId.isNotBlank()) {
            val byTrId = queryInboxCandidates(
                context = context,
                subscriptionId = expectedSubscriptionId,
                extraSelection = "${Telephony.Mms.TRANSACTION_ID} = ?",
                extraArgs = arrayOf(transactionId),
                excludedIds = excludedIds,
                sortOrder = "${Telephony.Mms._ID} DESC"
            )
            val matched = MmsParser.selectMatchingCandidate(
                candidates = byTrId,
                transactionId = transactionId,
                contentLocation = contentLocation,
                expectedFrom = expectedFrom,
                expectedSubscriptionId = expectedSubscriptionId,
                maxExistingMmsId = maxExistingMmsId,
                receivedAtMillis = receivedAtMillis,
                processedIds = excludedIds
            )
            if (matched != null) {
                return matched
            }
        }

        if (contentLocation.isNotBlank()) {
            val byCtLoc = queryInboxCandidates(
                context = context,
                subscriptionId = expectedSubscriptionId,
                extraSelection = "${Telephony.Mms.CONTENT_LOCATION} = ?",
                extraArgs = arrayOf(contentLocation),
                excludedIds = excludedIds,
                sortOrder = "${Telephony.Mms._ID} DESC"
            )
            val matched = MmsParser.selectMatchingCandidate(
                candidates = byCtLoc,
                transactionId = transactionId,
                contentLocation = contentLocation,
                expectedFrom = expectedFrom,
                expectedSubscriptionId = expectedSubscriptionId,
                maxExistingMmsId = maxExistingMmsId,
                receivedAtMillis = receivedAtMillis,
                processedIds = excludedIds
            )
            if (matched != null) {
                return matched
            }
        }

        if (MmsParser.cleanAddress(expectedFrom).isBlank()) {
            return null
        }

        val (boundSelection, boundArgs) = if (maxExistingMmsId >= 0L) {
            "${Telephony.Mms._ID} > ?" to arrayOf(maxExistingMmsId.toString())
        } else {
            val minDateSec = (receivedAtMillis / 1000L) - FALLBACK_DATE_SKEW_SECONDS
            "${Telephony.Mms.DATE} >= ?" to arrayOf(minDateSec.toString())
        }

        val recent = queryInboxCandidates(
            context = context,
            subscriptionId = expectedSubscriptionId,
            extraSelection = boundSelection,
            extraArgs = boundArgs,
            excludedIds = excludedIds,
            sortOrder = "${Telephony.Mms._ID} ASC"
        )

        return MmsParser.selectMatchingCandidate(
            candidates = recent,
            transactionId = transactionId,
            contentLocation = contentLocation,
            expectedFrom = expectedFrom,
            expectedSubscriptionId = expectedSubscriptionId,
            maxExistingMmsId = maxExistingMmsId,
            receivedAtMillis = receivedAtMillis,
            processedIds = excludedIds
        )
    }

    private fun buildBaseSelection(subscriptionId: Int): Pair<String, Array<String>> {
        val mTypeArg = PduHeaders.MESSAGE_TYPE_RETRIEVE_CONF.toString()
        if (subscriptionId >= 0) {
            val selection =
                "${Telephony.Mms.MESSAGE_TYPE} = ? AND (${Telephony.Mms.SUBSCRIPTION_ID} = ? OR ${Telephony.Mms.SUBSCRIPTION_ID} IS NULL OR ${Telephony.Mms.SUBSCRIPTION_ID} < 0)"
            return selection to arrayOf(mTypeArg, subscriptionId.toString())
        }
        return "${Telephony.Mms.MESSAGE_TYPE} = ?" to arrayOf(mTypeArg)
    }

    private fun queryInboxCandidates(
        context: Context,
        subscriptionId: Int,
        extraSelection: String,
        extraArgs: Array<String>,
        excludedIds: Set<Long>,
        sortOrder: String
    ): List<MmsInboxCandidate> {
        val projection = arrayOf(
            Telephony.Mms._ID,
            Telephony.Mms.TRANSACTION_ID,
            Telephony.Mms.CONTENT_LOCATION,
            Telephony.Mms.DATE,
            Telephony.Mms.SUBSCRIPTION_ID
        )
        val (baseSelection, baseArgs) = buildBaseSelection(subscriptionId)
        val selection = "$baseSelection AND ($extraSelection)"
        val selectionArgs = baseArgs + extraArgs

        val results = mutableListOf<MmsInboxCandidate>()
        try {
            context.contentResolver.query(
                Telephony.Mms.Inbox.CONTENT_URI,
                projection,
                selection,
                selectionArgs,
                sortOrder
            )?.use { cursor ->
                val idIdx = cursor.getColumnIndex(Telephony.Mms._ID)
                val trIdIdx = cursor.getColumnIndex(Telephony.Mms.TRANSACTION_ID)
                val ctLocIdx = cursor.getColumnIndex(Telephony.Mms.CONTENT_LOCATION)
                val dateIdx = cursor.getColumnIndex(Telephony.Mms.DATE)
                val subIdIdx = cursor.getColumnIndex(Telephony.Mms.SUBSCRIPTION_ID)

                while (cursor.moveToNext() && results.size < MAX_CANDIDATES_TO_SCAN) {
                    val mmsId = if (idIdx >= 0) cursor.getLong(idIdx) else continue
                    if (mmsId in excludedIds) {
                        continue
                    }
                    val trId = if (trIdIdx >= 0) cursor.getString(trIdIdx) else null
                    val ctLoc = if (ctLocIdx >= 0) cursor.getString(ctLocIdx) else null
                    val dateSec = if (dateIdx >= 0) cursor.getLong(dateIdx) else 0L
                    val subId = if (subIdIdx >= 0 && !cursor.isNull(subIdIdx)) cursor.getInt(subIdIdx) else null
                    val from = readSenderAddress(context, mmsId)

                    results.add(
                        MmsInboxCandidate(
                            id = mmsId,
                            transactionId = trId,
                            contentLocation = ctLoc,
                            dateSeconds = dateSec,
                            from = from,
                            subscriptionId = subId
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

    private fun readMmsParts(context: Context, mmsId: Long): PartsQueryResult {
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
        return try {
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
                    var bytes: ByteArray? = null
                    var readFailed = false
                    if (shouldReadStream) {
                        when (val readResult = readPartBytesWithLimit(context, partId, Constants.MAX_MMS_ATTACHMENT_SIZE)) {
                            is PartReadResult.Success -> bytes = readResult.bytes
                            is PartReadResult.Oversized -> bytes = null
                            is PartReadResult.ReadError -> readFailed = true
                        }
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
                            contentId = contentId,
                            readFailed = readFailed
                        )
                    )
                }
            }
            PartsQueryResult(parts = parts, queryFailed = false)
        } catch (e: Exception) {
            Timber.e(e, "Failed to read parts for MMS [$mmsId]")
            PartsQueryResult(parts = emptyList(), queryFailed = true)
        }
    }

    private fun readPartBytesWithLimit(context: Context, partId: String, maxBytes: Long): PartReadResult {
        val partUri = Uri.withAppendedPath(MMS_PART_CONTENT_URI, partId)
        return try {
            val stream = context.contentResolver.openInputStream(partUri)
            if (stream == null) {
                Timber.w("Null InputStream when opening MMS part [$partId]")
                return PartReadResult.ReadError
            }
            stream.use { input ->
                val out = ByteArrayOutputStream()
                val buffer = ByteArray(8192)
                var total = 0L
                var read = input.read(buffer)
                while (read >= 0) {
                    total += read
                    if (total > maxBytes) {
                        Timber.w("MMS part [$partId] exceeds maximum size [$maxBytes] bytes; skipping")
                        return PartReadResult.Oversized
                    }
                    out.write(buffer, 0, read)
                    read = input.read(buffer)
                }
                PartReadResult.Success(out.toByteArray())
            }
        } catch (e: Exception) {
            Timber.w(e, "Failed to read binary data for MMS part [$partId]")
            PartReadResult.ReadError
        }
    }
}
