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
    data class Found(
        val mms: DownloadedMms,
        val candidate: MmsInboxCandidate,
        val usedSenderFallback: Boolean
    ) : MmsLookupResult()
    object AlreadyProcessed : MmsLookupResult()
    object NotReady : MmsLookupResult()
    object ReadError : MmsLookupResult()
}

private sealed class CandidateSearchResult {
    data class Found(val candidate: MmsInboxCandidate, val usedSenderFallback: Boolean) : CandidateSearchResult()
    object AlreadyProcessed : CandidateSearchResult()
    object Deferred : CandidateSearchResult()
    object NotFound : CandidateSearchResult()
    object ReadError : CandidateSearchResult()
}

private sealed class AddressReadResult {
    data class Success(val address: String?) : AddressReadResult()
    object ReadError : AddressReadResult()
}

private data class CandidateQueryResult(
    val candidates: List<MmsInboxCandidate>,
    val queryFailed: Boolean
)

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
    private const val FALLBACK_DATE_SKEW_SECONDS = 120L
    private val MMS_PART_CONTENT_URI: Uri = Uri.parse("content://mms/part")

    fun hasReadSmsPermission(context: Context): Boolean {
        return ContextCompat.checkSelfPermission(context, Manifest.permission.READ_SMS) == PackageManager.PERMISSION_GRANTED
    }

    fun getLatestInboxMmsId(context: Context, subscriptionId: Int = -1): Long {
        return queryMaxInboxMmsId(context, subscriptionId, beforeDateSeconds = null)
    }

    fun getPreNotificationInboxMmsId(context: Context, sim: String, subscriptionId: Int, receivedAtMillis: Long): Long {
        val enabledAtMillis = Settings.getMmsForwardingEnabledAtMillis(context, sim)
        val cutoffSeconds = MmsParser.computePreNotificationCutoffSeconds(receivedAtMillis, enabledAtMillis)
        val preCutoffMaxId = queryMaxInboxMmsId(context, subscriptionId, beforeDateSeconds = cutoffSeconds)
        val subscriptionBaselineId = Settings.getMmsInboxBaselineId(context, subscriptionId)
        val simBaselineId = Settings.getMmsSimBaselineId(context, sim)
        val globalStartupBaselineId = Settings.getMmsInboxBaselineId(context, -1)
        return MmsParser.computePreNotificationWatermark(
            preCutoffMaxId,
            maxOf(subscriptionBaselineId, simBaselineId, globalStartupBaselineId)
        )
    }

    fun seedBaselineWatermark(context: Context) {
        if (!hasReadSmsPermission(context)) {
            return
        }
        val latest = getLatestInboxMmsId(context, subscriptionId = -1)
        Settings.seedMmsInboxBaselineIdIfAbsent(context, subscriptionId = -1, latestMmsId = latest)
    }

    private fun queryMaxInboxMmsId(context: Context, subscriptionId: Int, beforeDateSeconds: Long?): Long {
        if (!hasReadSmsPermission(context)) {
            Timber.w("READ_SMS permission not granted; cannot snapshot latest MMS inbox ID")
            return -1L
        }

        val projection = arrayOf(Telephony.Mms._ID)
        val (baseSelection, baseArgs) = buildBaseSelection(subscriptionId)
        val (selection, selectionArgs) = if (beforeDateSeconds != null) {
            "$baseSelection AND (${Telephony.Mms.DATE} < ?)" to (baseArgs + beforeDateSeconds.toString())
        } else {
            baseSelection to baseArgs
        }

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
    private val inFlightPendingKeys = mutableSetOf<String>()

    @Synchronized
    fun tryClaimPendingKey(uniqueKey: String): Boolean {
        return inFlightPendingKeys.add(uniqueKey)
    }

    @Synchronized
    fun releasePendingKey(uniqueKey: String) {
        inFlightPendingKeys.remove(uniqueKey)
    }

    @Synchronized
    fun getInFlightMmsIds(): Set<Long> {
        return inFlightMmsIds.toSet()
    }

    /**
     * Atomically verifies that [candidate] is not already processed, in-flight, owned by another
     * pending record, or reserved by another pending record's exact identifiers, then binds
     * [candidate.id] onto [recordKey] and claims it in-flight.
     */
    @Synchronized
    fun tryClaimAndBindMms(
        context: Context,
        recordKey: String,
        candidate: MmsInboxCandidate,
        usedSenderFallback: Boolean
    ): Boolean {
        if (candidate.id in inFlightMmsIds || candidate.id in Settings.getProcessedMmsIds(context)) {
            return false
        }
        val bound = Settings.tryBindPendingMmsId(context, recordKey, candidate, usedSenderFallback)
            ?: return false
        inFlightMmsIds.add(bound.matchedMmsId ?: candidate.id)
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
        record: PendingMmsRecord,
        processedIds: Set<Long>,
        inFlightIds: Set<Long> = emptySet(),
        otherPendingRecords: List<PendingMmsRecord> = emptyList(),
        allowSenderFallback: Boolean = true
    ): MmsLookupResult {
        if (!hasReadSmsPermission(context)) {
            Timber.w("READ_SMS permission not granted; cannot query MMS inbox")
            return MmsLookupResult.NotReady
        }

        val boundId = record.matchedMmsId
        val foundSearch: CandidateSearchResult.Found = if (boundId != null) {
            if (boundId in processedIds) {
                return MmsLookupResult.AlreadyProcessed
            }
            if (boundId in inFlightIds) {
                return MmsLookupResult.NotReady
            }
            when (val bound = findCandidateById(context, boundId, record.subscriptionId)) {
                is CandidateSearchResult.Found -> bound
                is CandidateSearchResult.NotFound -> return MmsLookupResult.NotReady
                is CandidateSearchResult.ReadError -> return MmsLookupResult.ReadError
                is CandidateSearchResult.AlreadyProcessed -> return MmsLookupResult.AlreadyProcessed
                is CandidateSearchResult.Deferred -> return MmsLookupResult.NotReady
            }
        } else {
            val otherBoundIds = otherPendingRecords.mapNotNull { it.matchedMmsId }.toSet()
            when (
                val search = findMatchingCandidate(
                    context = context,
                    record = record,
                    processedIds = processedIds,
                    inFlightIds = inFlightIds + otherBoundIds,
                    otherPendingRecords = otherPendingRecords,
                    allowSenderFallback = allowSenderFallback
                )
            ) {
                is CandidateSearchResult.Found -> search
                is CandidateSearchResult.AlreadyProcessed -> return MmsLookupResult.AlreadyProcessed
                is CandidateSearchResult.Deferred, is CandidateSearchResult.NotFound -> return MmsLookupResult.NotReady
                is CandidateSearchResult.ReadError -> return MmsLookupResult.ReadError
            }
        }

        val matched = foundSearch.candidate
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

        val from = MmsParser.resolveSenderAddress(matched.from, record.from, ownerPhoneNumber = record.to)
        return MmsLookupResult.Found(
            mms = DownloadedMms(
                id = matched.id,
                from = from,
                content = extracted.content,
                attachments = extracted.attachments
            ),
            candidate = matched,
            usedSenderFallback = foundSearch.usedSenderFallback
        )
    }

    private fun findCandidateById(context: Context, mmsId: Long, subscriptionId: Int): CandidateSearchResult {
        val byId = queryExactInboxCandidates(
            context = context,
            subscriptionId = subscriptionId,
            extraSelection = "${Telephony.Mms._ID} = ?",
            extraArgs = arrayOf(mmsId.toString())
        )
        if (byId.queryFailed) {
            return CandidateSearchResult.ReadError
        }
        val candidate = byId.candidates.firstOrNull() ?: return CandidateSearchResult.NotFound
        return resolveCandidateWithSender(context, candidate, usedSenderFallback = false)
    }

    private fun findMatchingCandidate(
        context: Context,
        record: PendingMmsRecord,
        processedIds: Set<Long>,
        inFlightIds: Set<Long>,
        otherPendingRecords: List<PendingMmsRecord>,
        allowSenderFallback: Boolean
    ): CandidateSearchResult {
        if (record.transactionId.isNotBlank()) {
            val byTrId = queryExactInboxCandidates(
                context = context,
                subscriptionId = record.subscriptionId,
                extraSelection = "${Telephony.Mms.TRANSACTION_ID} = ?",
                extraArgs = arrayOf(record.transactionId)
            )
            if (byTrId.queryFailed) {
                return CandidateSearchResult.ReadError
            }
            when (
                val res = MmsParser.resolveExactCandidateMatch(
                    candidates = byTrId.candidates,
                    expectedSubscriptionId = record.subscriptionId,
                    expectedContentLocation = record.contentLocation,
                    maxExistingMmsId = record.maxExistingMmsId,
                    receivedAtMillis = record.receivedAtMillis,
                    processedIds = processedIds,
                    inFlightIds = inFlightIds
                )
            ) {
                is ExactCandidateResolution.Available -> return resolveCandidateWithSender(context, res.candidate, usedSenderFallback = false)
                is ExactCandidateResolution.AlreadyProcessed -> return CandidateSearchResult.AlreadyProcessed
                is ExactCandidateResolution.InFlight -> return CandidateSearchResult.Deferred
                is ExactCandidateResolution.NoMatch -> Unit
            }
        }

        if (record.contentLocation.isNotBlank()) {
            val byCtLoc = queryExactInboxCandidates(
                context = context,
                subscriptionId = record.subscriptionId,
                extraSelection = "${Telephony.Mms.CONTENT_LOCATION} = ?",
                extraArgs = arrayOf(record.contentLocation)
            )
            if (byCtLoc.queryFailed) {
                return CandidateSearchResult.ReadError
            }
            when (
                val res = MmsParser.resolveExactCandidateMatch(
                    candidates = byCtLoc.candidates,
                    expectedSubscriptionId = record.subscriptionId,
                    expectedContentLocation = record.contentLocation,
                    maxExistingMmsId = record.maxExistingMmsId,
                    receivedAtMillis = record.receivedAtMillis,
                    processedIds = processedIds,
                    inFlightIds = inFlightIds
                )
            ) {
                is ExactCandidateResolution.Available -> return resolveCandidateWithSender(context, res.candidate, usedSenderFallback = false)
                is ExactCandidateResolution.AlreadyProcessed -> return CandidateSearchResult.AlreadyProcessed
                is ExactCandidateResolution.InFlight -> return CandidateSearchResult.Deferred
                is ExactCandidateResolution.NoMatch -> Unit
            }
        }

        if (!allowSenderFallback) {
            return CandidateSearchResult.NotFound
        }

        val cleanExpectedFrom = MmsParser.cleanAddress(record.from)
        if (cleanExpectedFrom.isBlank()) {
            return CandidateSearchResult.NotFound
        }

        return findFallbackCandidateBySender(
            context = context,
            expectedFrom = cleanExpectedFrom,
            ownerPhoneNumber = record.to,
            subscriptionId = record.subscriptionId,
            maxExistingMmsId = record.maxExistingMmsId,
            receivedAtMillis = record.receivedAtMillis,
            excludedIds = processedIds + inFlightIds,
            otherPendingRecords = otherPendingRecords
        )
    }

    private fun resolveCandidateWithSender(
        context: Context,
        candidate: MmsInboxCandidate,
        usedSenderFallback: Boolean
    ): CandidateSearchResult {
        return when (val addrResult = readSenderAddress(context, candidate.id)) {
            is AddressReadResult.Success -> CandidateSearchResult.Found(candidate.copy(from = addrResult.address), usedSenderFallback)
            is AddressReadResult.ReadError -> CandidateSearchResult.ReadError
        }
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

    private fun queryExactInboxCandidates(
        context: Context,
        subscriptionId: Int,
        extraSelection: String,
        extraArgs: Array<String>
    ): CandidateQueryResult {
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
        return try {
            val cursor = context.contentResolver.query(
                Telephony.Mms.Inbox.CONTENT_URI,
                projection,
                selection,
                selectionArgs,
                "${Telephony.Mms._ID} DESC"
            ) ?: return CandidateQueryResult(emptyList(), queryFailed = true)

            cursor.use {
                val idIdx = it.getColumnIndex(Telephony.Mms._ID)
                val trIdIdx = it.getColumnIndex(Telephony.Mms.TRANSACTION_ID)
                val ctLocIdx = it.getColumnIndex(Telephony.Mms.CONTENT_LOCATION)
                val dateIdx = it.getColumnIndex(Telephony.Mms.DATE)
                val subIdIdx = it.getColumnIndex(Telephony.Mms.SUBSCRIPTION_ID)

                while (it.moveToNext()) {
                    val mmsId = if (idIdx >= 0) it.getLong(idIdx) else continue
                    val trId = if (trIdIdx >= 0) it.getString(trIdIdx) else null
                    val ctLoc = if (ctLocIdx >= 0) it.getString(ctLocIdx) else null
                    val dateSec = if (dateIdx >= 0) it.getLong(dateIdx) else 0L
                    val subId = if (subIdIdx >= 0 && !it.isNull(subIdIdx)) it.getInt(subIdIdx) else null
                    results.add(
                        MmsInboxCandidate(
                            id = mmsId,
                            transactionId = trId,
                            contentLocation = ctLoc,
                            dateSeconds = dateSec,
                            from = null,
                            subscriptionId = subId
                        )
                    )
                }
            }
            CandidateQueryResult(results, queryFailed = false)
        } catch (e: Exception) {
            Timber.e(e, "Failed to query exact MMS inbox candidates")
            CandidateQueryResult(emptyList(), queryFailed = true)
        }
    }

    private fun findFallbackCandidateBySender(
        context: Context,
        expectedFrom: String,
        ownerPhoneNumber: String,
        subscriptionId: Int,
        maxExistingMmsId: Long,
        receivedAtMillis: Long,
        excludedIds: Set<Long>,
        otherPendingRecords: List<PendingMmsRecord>
    ): CandidateSearchResult {
        val projection = arrayOf(
            Telephony.Mms._ID,
            Telephony.Mms.TRANSACTION_ID,
            Telephony.Mms.CONTENT_LOCATION,
            Telephony.Mms.DATE,
            Telephony.Mms.SUBSCRIPTION_ID
        )
        val (baseSelection, baseArgs) = buildBaseSelection(subscriptionId)
        val (boundSelection, boundArgs) = if (maxExistingMmsId >= 0L) {
            "${Telephony.Mms._ID} > ?" to arrayOf(maxExistingMmsId.toString())
        } else {
            val minDateSec = (receivedAtMillis / 1000L) - FALLBACK_DATE_SKEW_SECONDS
            "${Telephony.Mms.DATE} >= ?" to arrayOf(minDateSec.toString())
        }
        val selection = "$baseSelection AND ($boundSelection)"
        val selectionArgs = baseArgs + boundArgs

        return try {
            val cursor = context.contentResolver.query(
                Telephony.Mms.Inbox.CONTENT_URI,
                projection,
                selection,
                selectionArgs,
                "${Telephony.Mms._ID} ASC"
            ) ?: return CandidateSearchResult.ReadError

            var sawAddressReadError = false
            cursor.use {
                val idIdx = it.getColumnIndex(Telephony.Mms._ID)
                val trIdIdx = it.getColumnIndex(Telephony.Mms.TRANSACTION_ID)
                val ctLocIdx = it.getColumnIndex(Telephony.Mms.CONTENT_LOCATION)
                val dateIdx = it.getColumnIndex(Telephony.Mms.DATE)
                val subIdIdx = it.getColumnIndex(Telephony.Mms.SUBSCRIPTION_ID)

                while (it.moveToNext()) {
                    val mmsId = if (idIdx >= 0) it.getLong(idIdx) else continue
                    if (mmsId in excludedIds) {
                        continue
                    }
                    val trId = if (trIdIdx >= 0) it.getString(trIdIdx) else null
                    val ctLoc = if (ctLocIdx >= 0) it.getString(ctLocIdx) else null
                    val dateSec = if (dateIdx >= 0) it.getLong(dateIdx) else 0L
                    val subId = if (subIdIdx >= 0 && !it.isNull(subIdIdx)) it.getInt(subIdIdx) else null

                    val prelimCandidate = MmsInboxCandidate(
                        id = mmsId,
                        transactionId = trId,
                        contentLocation = ctLoc,
                        dateSeconds = dateSec,
                        from = null,
                        subscriptionId = subId
                    )
                    if (MmsParser.isReservedByOtherPendingRecord(prelimCandidate, otherPendingRecords)) {
                        continue
                    }

                    when (val addrResult = readSenderAddress(context, mmsId)) {
                        is AddressReadResult.ReadError -> {
                            sawAddressReadError = true
                        }

                        is AddressReadResult.Success -> {
                            val candidate = prelimCandidate.copy(from = addrResult.address)
                            val matched = MmsParser.selectMatchingCandidate(
                                candidates = listOf(candidate),
                                transactionId = "",
                                contentLocation = "",
                                expectedFrom = expectedFrom,
                                expectedSubscriptionId = subscriptionId,
                                maxExistingMmsId = maxExistingMmsId,
                                receivedAtMillis = receivedAtMillis,
                                processedIds = excludedIds,
                                ownerPhoneNumber = ownerPhoneNumber,
                                otherPendingRecords = otherPendingRecords
                            )
                            if (matched != null) {
                                return CandidateSearchResult.Found(matched, usedSenderFallback = true)
                            }
                        }
                    }
                }
            }
            if (sawAddressReadError) CandidateSearchResult.ReadError else CandidateSearchResult.NotFound
        } catch (e: Exception) {
            Timber.e(e, "Failed to query fallback MMS inbox candidates")
            CandidateSearchResult.ReadError
        }
    }

    private fun readSenderAddress(context: Context, mmsId: Long): AddressReadResult {
        val addrUri = Telephony.Mms.CONTENT_URI.buildUpon()
            .appendPath(mmsId.toString())
            .appendPath("addr")
            .build()
        val projection = arrayOf(Telephony.Mms.Addr.ADDRESS)
        val selection = "${Telephony.Mms.Addr.TYPE} = ?"
        val selectionArgs = arrayOf(PduHeaders.FROM.toString())

        return try {
            val cursor = context.contentResolver.query(
                addrUri,
                projection,
                selection,
                selectionArgs,
                null
            ) ?: return AddressReadResult.ReadError

            cursor.use {
                while (it.moveToNext()) {
                    val addr = MmsParser.cleanAddress(it.getString(0))
                    if (addr.isNotBlank()) {
                        return AddressReadResult.Success(addr)
                    }
                }
                AddressReadResult.Success(null)
            }
        } catch (e: Exception) {
            Timber.w(e, "Failed to read sender address for MMS [$mmsId]")
            AddressReadResult.ReadError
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
            val cursor = context.contentResolver.query(
                MMS_PART_CONTENT_URI,
                projection,
                selection,
                selectionArgs,
                null
            ) ?: return PartsQueryResult(parts = emptyList(), queryFailed = true)

            cursor.use { cursor ->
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
