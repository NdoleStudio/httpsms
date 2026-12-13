package com.httpsms

import com.beust.klaxon.Klaxon
import com.google.android.mms.pdu_alt.CharacterSets
import com.google.android.mms.pdu_alt.NotificationInd
import com.google.android.mms.pdu_alt.PduHeaders
import com.google.android.mms.pdu_alt.PduParser
import com.google.android.mms.pdu_alt.RetrieveConf
import com.google.i18n.phonenumbers.PhoneNumberUtil
import timber.log.Timber
import java.nio.charset.Charset
import java.security.MessageDigest

sealed class ParsedMmsPdu {
    data class Notification(
        val from: String,
        val transactionId: String,
        val contentLocation: String
    ) : ParsedMmsPdu()

    data class Retrieved(
        val from: String,
        val content: String,
        val attachments: List<MmsAttachmentData>
    ) : ParsedMmsPdu()

    data class Unsupported(val pduTypeName: String) : ParsedMmsPdu()
}

data class MmsAttachmentData(
    val name: String,
    val contentType: String,
    val data: ByteArray
) {
    override fun equals(other: Any?): Boolean {
        if (this === other) return true
        if (other !is MmsAttachmentData) return false
        return name == other.name && contentType == other.contentType && data.contentEquals(other.data)
    }

    override fun hashCode(): Int {
        var result = name.hashCode()
        result = 31 * result + contentType.hashCode()
        result = 31 * result + data.contentHashCode()
        return result
    }
}

data class MmsPartInput(
    val contentType: String?,
    val text: String?,
    val data: ByteArray?,
    val charset: Int,
    val name: String?,
    val fileName: String?,
    val contentLocation: String?,
    val contentId: String?,
    val readFailed: Boolean = false
) {
    override fun equals(other: Any?): Boolean {
        if (this === other) return true
        if (other !is MmsPartInput) return false
        return contentType == other.contentType &&
            text == other.text &&
            (data?.contentEquals(other.data) ?: (other.data == null)) &&
            charset == other.charset &&
            name == other.name &&
            fileName == other.fileName &&
            contentLocation == other.contentLocation &&
            contentId == other.contentId &&
            readFailed == other.readFailed
    }

    override fun hashCode(): Int {
        var result = contentType?.hashCode() ?: 0
        result = 31 * result + (text?.hashCode() ?: 0)
        result = 31 * result + (data?.contentHashCode() ?: 0)
        result = 31 * result + charset
        result = 31 * result + (name?.hashCode() ?: 0)
        result = 31 * result + (fileName?.hashCode() ?: 0)
        result = 31 * result + (contentLocation?.hashCode() ?: 0)
        result = 31 * result + (contentId?.hashCode() ?: 0)
        result = 31 * result + readFailed.hashCode()
        return result
    }
}

data class MmsContentResult(
    val content: String,
    val attachments: List<MmsAttachmentData>,
    val hasReadError: Boolean = false
)

data class MmsInboxCandidate(
    val id: Long,
    val transactionId: String?,
    val contentLocation: String?,
    val dateSeconds: Long,
    val from: String?,
    val subscriptionId: Int? = null
)

sealed class ExactCandidateResolution {
    data class Available(val candidate: MmsInboxCandidate) : ExactCandidateResolution()
    object AlreadyProcessed : ExactCandidateResolution()
    object InFlight : ExactCandidateResolution()
    object NoMatch : ExactCandidateResolution()
}

data class PendingMmsRecord(
    val sim: String,
    val to: String,
    val from: String,
    val timestamp: String,
    val transactionId: String,
    val contentLocation: String,
    val subscriptionId: Int,
    val maxExistingMmsId: Long,
    val receivedAtMillis: Long,
    val accountFingerprint: String = "",
    val matchedMmsId: Long? = null
) {
    fun uniqueKey(): String = MmsParser.buildUniqueWorkName(
        sim = sim,
        subscriptionId = subscriptionId,
        transactionId = transactionId,
        contentLocation = contentLocation,
        receivedAtMillis = receivedAtMillis
    )

    companion object {
        fun serializeList(records: List<PendingMmsRecord>): String {
            return Klaxon().toJsonString(records)
        }

        fun deserializeList(json: String?): List<PendingMmsRecord> {
            if (json.isNullOrBlank()) {
                return emptyList()
            }
            return try {
                Klaxon().parseArray<PendingMmsRecord>(json) ?: emptyList()
            } catch (e: Exception) {
                Timber.w(e, "Failed to deserialize pending MMS records")
                emptyList()
            }
        }

        fun pruneExpired(records: List<PendingMmsRecord>, nowMillis: Long): List<PendingMmsRecord> {
            return records.filter { nowMillis - it.receivedAtMillis <= Constants.PENDING_MMS_TTL_MS }
        }

        fun upsertPreservingExisting(
            existing: List<PendingMmsRecord>,
            incoming: PendingMmsRecord
        ): Pair<PendingMmsRecord, List<PendingMmsRecord>> {
            val key = incoming.uniqueKey()
            val match = existing.firstOrNull {
                it.uniqueKey() == key && it.accountFingerprint == incoming.accountFingerprint
            }
            if (match != null) {
                return match to existing
            }
            val updated = existing.filter { it.uniqueKey() != key } + incoming
            return incoming to updated
        }

        fun tryBindMmsId(
            existing: List<PendingMmsRecord>,
            recordKey: String,
            candidate: MmsInboxCandidate,
            usedSenderFallback: Boolean
        ): Pair<PendingMmsRecord, List<PendingMmsRecord>>? {
            val target = existing.firstOrNull { it.uniqueKey() == recordKey } ?: return null
            if (target.matchedMmsId != null && target.matchedMmsId != candidate.id) {
                return null
            }

            val others = existing.filter { it.uniqueKey() != recordKey }
            if (others.any { it.matchedMmsId == candidate.id }) {
                return null
            }
            if (usedSenderFallback && MmsParser.isReservedByOtherPendingRecord(candidate, others)) {
                return null
            }

            val bound = if (target.matchedMmsId == candidate.id) target else target.copy(matchedMmsId = candidate.id)
            val updated = existing.map { if (it.uniqueKey() == recordKey) bound else it }
            return bound to updated
        }
    }
}

object MmsParser {
    private const val FALLBACK_DATE_SKEW_SECONDS = 120L

    private val contentTypeExtensions = mapOf(
        "image/jpeg" to ".jpg",
        "image/png" to ".png",
        "image/gif" to ".gif",
        "image/webp" to ".webp",
        "image/bmp" to ".bmp",
        "video/mp4" to ".mp4",
        "video/3gpp" to ".3gp",
        "audio/mpeg" to ".mp3",
        "audio/ogg" to ".ogg",
        "audio/amr" to ".amr",
        "application/pdf" to ".pdf",
        "text/vcard" to ".vcf",
        "text/x-vcard" to ".vcf"
    )

    private val contentTypeAliases = mapOf(
        "image/jpg" to "image/jpeg",
        "image/pjpeg" to "image/jpeg",
        "image/x-png" to "image/png",
        "image/x-ms-bmp" to "image/bmp",
        "audio/mp3" to "audio/mpeg",
        "audio/x-mpeg" to "audio/mpeg",
        "audio/amr-nb" to "audio/amr",
        "audio/amr-wb" to "audio/amr",
        "video/3gp" to "video/3gpp"
    )

    fun parsePushData(pushData: ByteArray): ParsedMmsPdu? {
        val pdu = try {
            PduParser(pushData, true).parse() ?: PduParser(pushData, false).parse()
        } catch (e: Exception) {
            Timber.e(e, "Failed to parse MMS WAP push PDU")
            return null
        } ?: return null

        return when (pdu) {
            is NotificationInd -> {
                val from = cleanAddress(pdu.from?.string)
                val transactionId = pdu.transactionId?.let { String(it, Charsets.UTF_8).trim() } ?: ""
                val contentLocation = pdu.contentLocation?.let { String(it, Charsets.UTF_8).trim() } ?: ""
                ParsedMmsPdu.Notification(
                    from = from,
                    transactionId = transactionId,
                    contentLocation = contentLocation
                )
            }

            is RetrieveConf -> {
                val from = cleanAddress(pdu.from?.string)
                val body = pdu.body
                val parts = mutableListOf<MmsPartInput>()
                if (body != null) {
                    for (i in 0 until body.partsNum) {
                        val part = body.getPart(i) ?: continue
                        parts.add(
                            MmsPartInput(
                                contentType = part.contentType?.let { String(it, Charsets.UTF_8) },
                                text = null,
                                data = part.data,
                                charset = part.charset,
                                name = part.name?.let { String(it, Charsets.UTF_8) },
                                fileName = part.filename?.let { String(it, Charsets.UTF_8) },
                                contentLocation = part.contentLocation?.let { String(it, Charsets.UTF_8) },
                                contentId = part.contentId?.let { String(it, Charsets.UTF_8) }
                            )
                        )
                    }
                }
                val extracted = extractContentAndAttachments(parts)
                ParsedMmsPdu.Retrieved(
                    from = from,
                    content = extracted.content,
                    attachments = extracted.attachments
                )
            }

            else -> ParsedMmsPdu.Unsupported(pdu.javaClass.simpleName)
        }
    }

    fun normalizeContentType(rawContentType: String?): String {
        val base = rawContentType
            ?.substringBefore(';')
            ?.trim()
            ?.lowercase()
            ?: return ""
        return contentTypeAliases[base] ?: base
    }

    fun isAllowedAttachmentType(contentType: String): Boolean {
        return contentTypeExtensions.containsKey(contentType)
    }

    fun resolveCharset(mibEnum: Int): Charset {
        if (mibEnum <= 0 || mibEnum == CharacterSets.ANY_CHARSET) {
            return Charsets.UTF_8
        }
        return try {
            val mimeName = CharacterSets.getMimeName(mibEnum)
            if (mimeName.isNullOrBlank() || mimeName == CharacterSets.MIMENAME_ANY_CHARSET) {
                Charsets.UTF_8
            } else {
                Charset.forName(mimeName)
            }
        } catch (_: Exception) {
            Charsets.UTF_8
        }
    }

    fun extractContentAndAttachments(parts: List<MmsPartInput>): MmsContentResult {
        val textParts = mutableListOf<String>()
        val attachments = mutableListOf<MmsAttachmentData>()
        var totalAttachmentSize = 0L
        var totalEncodedAttachmentSize = 0L
        var hasReadError = false

        for ((index, part) in parts.withIndex()) {
            val contentType = normalizeContentType(part.contentType)
            if (contentType.isEmpty()) {
                continue
            }

            if (contentType == "text/plain") {
                if (part.readFailed) {
                    hasReadError = true
                    continue
                }
                val decoded = when {
                    part.data != null && part.data.isNotEmpty() -> String(part.data, resolveCharset(part.charset))
                    !part.text.isNullOrEmpty() -> part.text
                    else -> null
                }
                if (!decoded.isNullOrEmpty()) {
                    textParts.add(decoded)
                }
                continue
            }

            if (!isAllowedAttachmentType(contentType)) {
                Timber.d("Skipping unsupported MMS part with content type [$contentType]")
                continue
            }

            if (part.readFailed) {
                hasReadError = true
                continue
            }

            val data = part.data
            if (data == null || data.isEmpty()) {
                Timber.d("Skipping empty MMS attachment part at index [$index]")
                continue
            }

            if (attachments.size >= Constants.MAX_MMS_ATTACHMENT_COUNT) {
                Timber.w("Skipping MMS attachment at index [$index]: maximum attachment count [${Constants.MAX_MMS_ATTACHMENT_COUNT}] reached")
                continue
            }

            val size = data.size.toLong()
            if (size > Constants.MAX_MMS_ATTACHMENT_SIZE) {
                Timber.w("Skipping MMS attachment at index [$index]: size [$size] exceeds maximum [${Constants.MAX_MMS_ATTACHMENT_SIZE}]")
                continue
            }

            val encodedSize = ((size + 2L) / 3L) * 4L
            if (totalAttachmentSize + size > Constants.MAX_MMS_TOTAL_ATTACHMENT_SIZE ||
                totalEncodedAttachmentSize + encodedSize > Constants.MAX_MMS_TOTAL_ENCODED_ATTACHMENT_SIZE
            ) {
                Timber.w("Skipping MMS attachment at index [$index]: serialized payload size exceeds request body budget")
                continue
            }

            val fileName = resolveAttachmentName(part, contentType, index)
            attachments.add(
                MmsAttachmentData(
                    name = fileName,
                    contentType = contentType,
                    data = data
                )
            )
            totalAttachmentSize += size
            totalEncodedAttachmentSize += encodedSize
        }

        return MmsContentResult(
            content = textParts.joinToString("\n"),
            attachments = attachments,
            hasReadError = hasReadError
        )
    }

    fun resolveExactCandidateMatch(
        candidates: List<MmsInboxCandidate>,
        expectedSubscriptionId: Int,
        expectedContentLocation: String,
        maxExistingMmsId: Long,
        receivedAtMillis: Long,
        processedIds: Set<Long>,
        inFlightIds: Set<Long>
    ): ExactCandidateResolution {
        val cleanExpectedLoc = expectedContentLocation.trim()
        val minDateSeconds = (receivedAtMillis / 1000L) - FALLBACK_DATE_SKEW_SECONDS

        val scoped = candidates.filter { candidate ->
            if (!matchesSubscription(candidate.subscriptionId, expectedSubscriptionId)) {
                return@filter false
            }
            val candidateLoc = candidate.contentLocation?.trim().orEmpty()
            // Reject rows that carry a different content location (carrier reused tr_id).
            if (cleanExpectedLoc.isNotEmpty() && candidateLoc.isNotEmpty() && candidateLoc != cleanExpectedLoc) {
                return@filter false
            }
            val exactLocationMatch = cleanExpectedLoc.isNotEmpty() && candidateLoc == cleanExpectedLoc
            val isNewerThanSnapshot = maxExistingMmsId >= 0L && candidate.id > maxExistingMmsId
            val isRecent = candidate.dateSeconds >= minDateSeconds
            exactLocationMatch || isNewerThanSnapshot || isRecent
        }
        if (scoped.isEmpty()) {
            return ExactCandidateResolution.NoMatch
        }

        val available = scoped
            .filter { it.id !in processedIds && it.id !in inFlightIds }
            .maxByOrNull { it.id }
        if (available != null) {
            return ExactCandidateResolution.Available(available)
        }

        if (scoped.any { it.id in inFlightIds }) {
            return ExactCandidateResolution.InFlight
        }

        return ExactCandidateResolution.AlreadyProcessed
    }

    fun prepareContentForUpload(content: String, encrypted: Boolean, encryptionKey: String?): String {
        if (!encrypted || encryptionKey.isNullOrEmpty()) {
            return truncateToMaxChars(content, Constants.MAX_MESSAGE_CONTENT_LENGTH)
        }

        // AES/CFB/NoPadding adds a 16-byte IV and Base64 expands 3 bytes -> 4 chars:
        // ((16 + plainUtf8Bytes + 2) / 3) * 4 <= MAX_MESSAGE_CONTENT_LENGTH (2048) => plainUtf8Bytes <= 1520.
        val maxEncryptedRawBytes = (Constants.MAX_MESSAGE_CONTENT_LENGTH / 4) * 3
        val maxPlainUtf8Bytes = (maxEncryptedRawBytes - 16).coerceAtLeast(0)
        val truncatedPlain = truncateToMaxUtf8Bytes(content, maxPlainUtf8Bytes)
        return Encrypter.encrypt(encryptionKey, truncatedPlain)
    }

    fun computeAccountFingerprint(serverUrl: String, apiKey: String): String {
        if (apiKey.isBlank()) {
            return ""
        }
        return sha256Hex("${serverUrl.trim()}|${apiKey.trim()}").take(32)
    }

    private fun truncateToMaxChars(text: String, maxChars: Int): String {
        if (text.length <= maxChars) {
            return text
        }
        var end = maxChars
        if (end > 0 && Character.isHighSurrogate(text[end - 1])) {
            end--
        }
        return text.substring(0, end)
    }

    private fun truncateToMaxUtf8Bytes(text: String, maxBytes: Int): String {
        if (text.toByteArray(Charsets.UTF_8).size <= maxBytes) {
            return text
        }
        val sb = StringBuilder()
        var byteCount = 0
        var i = 0
        while (i < text.length) {
            val codePoint = text.codePointAt(i)
            val charCount = Character.charCount(codePoint)
            val piece = text.substring(i, i + charCount)
            val pieceBytes = piece.toByteArray(Charsets.UTF_8).size
            if (byteCount + pieceBytes > maxBytes) {
                break
            }
            sb.append(piece)
            byteCount += pieceBytes
            i += charCount
        }
        return sb.toString()
    }

    fun selectMatchingCandidate(
        candidates: List<MmsInboxCandidate>,
        transactionId: String,
        contentLocation: String,
        expectedFrom: String,
        expectedSubscriptionId: Int = -1,
        maxExistingMmsId: Long,
        receivedAtMillis: Long,
        processedIds: Set<Long>,
        ownerPhoneNumber: String = "",
        otherPendingRecords: List<PendingMmsRecord> = emptyList()
    ): MmsInboxCandidate? {
        val eligible = candidates.filter { candidate ->
            candidate.id !in processedIds && matchesSubscription(candidate.subscriptionId, expectedSubscriptionId)
        }
        if (eligible.isEmpty()) {
            return null
        }

        if (transactionId.isNotBlank()) {
            val byTransactionId = eligible
                .filter { it.transactionId?.trim() == transactionId }
                .maxByOrNull { it.id }
            if (byTransactionId != null) {
                return byTransactionId
            }
        }

        if (contentLocation.isNotBlank()) {
            val byContentLocation = eligible
                .filter { it.contentLocation?.trim() == contentLocation }
                .maxByOrNull { it.id }
            if (byContentLocation != null) {
                return byContentLocation
            }
        }

        // Without a known sender, never fall back to an arbitrary row whose identifiers did not match.
        val cleanExpectedFrom = cleanAddress(expectedFrom)
        if (cleanExpectedFrom.isBlank()) {
            return null
        }

        val minDateSeconds = (receivedAtMillis / 1000L) - FALLBACK_DATE_SKEW_SECONDS
        val newlyInserted = eligible
            .filter { candidate ->
                val inWindow = if (maxExistingMmsId >= 0L) {
                    candidate.id > maxExistingMmsId
                } else {
                    candidate.dateSeconds >= minDateSeconds
                }
                inWindow && !isReservedByOtherPendingRecord(candidate, otherPendingRecords)
            }
            .sortedBy { it.id }

        if (newlyInserted.isEmpty()) {
            return null
        }

        return newlyInserted.firstOrNull { candidate ->
            val candidateFrom = cleanAddress(candidate.from)
            candidateFrom.isNotBlank() && phoneNumbersMatch(cleanExpectedFrom, candidateFrom, ownerPhoneNumber)
        }
    }

    fun isReservedByOtherPendingRecord(
        candidate: MmsInboxCandidate,
        otherPendingRecords: List<PendingMmsRecord>
    ): Boolean {
        val candidateTr = candidate.transactionId?.trim().orEmpty()
        val candidateLoc = candidate.contentLocation?.trim().orEmpty()
        return otherPendingRecords.any { other ->
            if (!matchesSubscription(candidate.subscriptionId, other.subscriptionId)) {
                return@any false
            }
            if (other.matchedMmsId != null && other.matchedMmsId == candidate.id) {
                return@any true
            }
            val otherTr = other.transactionId.trim()
            val otherLoc = other.contentLocation.trim()
            val locMatch = otherLoc.isNotEmpty() && candidateLoc == otherLoc
            val trMatch = otherTr.isNotEmpty() && candidateTr == otherTr &&
                (otherLoc.isEmpty() || candidateLoc.isEmpty() || candidateLoc == otherLoc)
            locMatch || trMatch
        }
    }

    private const val PRE_NOTIFICATION_RACE_WINDOW_SECONDS = 30L

    fun computePreNotificationCutoffSeconds(receivedAtMillis: Long, forwardingEnabledAtMillis: Long): Long {
        val rewoundSec = (receivedAtMillis / 1000L) - PRE_NOTIFICATION_RACE_WINDOW_SECONDS
        val enabledSec = if (forwardingEnabledAtMillis > 0L) forwardingEnabledAtMillis / 1000L else Long.MIN_VALUE
        return maxOf(rewoundSec, enabledSec)
    }

    fun computePreNotificationWatermark(preCutoffMaxId: Long, baselineMmsId: Long): Long {
        return maxOf(preCutoffMaxId, baselineMmsId)
    }

    fun recordProcessedMmsId(ledger: Map<Long, Long>, mmsId: Long, processedAtMillis: Long): Map<Long, Long> {
        return ledger + (mmsId to processedAtMillis)
    }

    fun serializeProcessedMmsLedger(ledger: Map<Long, Long>): String {
        return ledger.entries.joinToString(",") { "${it.key}:${it.value}" }
    }

    fun deserializeProcessedMmsLedger(raw: String?, nowMillis: Long): Map<Long, Long> {
        if (raw.isNullOrBlank()) {
            return emptyMap()
        }
        val result = linkedMapOf<Long, Long>()
        for (entry in raw.split(",")) {
            val trimmed = entry.trim()
            if (trimmed.isEmpty()) continue
            val parts = trimmed.split(":")
            val id = parts[0].trim().toLongOrNull() ?: continue
            // Legacy entries without timestamp are treated as recorded now so they expire after one TTL.
            val recordedAt = if (parts.size >= 2) parts[1].trim().toLongOrNull() ?: nowMillis else nowMillis
            if (nowMillis - recordedAt <= Constants.PENDING_MMS_TTL_MS) {
                result[id] = recordedAt
            }
        }
        return result
    }

    fun serializeProcessedKeys(ledger: Map<String, Long>): String {
        return ledger.entries.joinToString(",") { "${it.key}:${it.value}" }
    }

    fun deserializeProcessedKeys(raw: String?, nowMillis: Long): Map<String, Long> {
        if (raw.isNullOrBlank()) {
            return emptyMap()
        }
        val result = linkedMapOf<String, Long>()
        for (entry in raw.split(",")) {
            val trimmed = entry.trim()
            if (trimmed.isEmpty()) continue
            val sep = trimmed.lastIndexOf(':')
            if (sep <= 0) continue
            val key = trimmed.substring(0, sep)
            val recordedAt = trimmed.substring(sep + 1).toLongOrNull() ?: continue
            if (nowMillis - recordedAt <= Constants.PENDING_MMS_TTL_MS) {
                result[key] = recordedAt
            }
        }
        return result
    }

    private fun matchesSubscription(candidateSubscriptionId: Int?, expectedSubscriptionId: Int): Boolean {
        if (expectedSubscriptionId < 0) {
            return true
        }
        if (candidateSubscriptionId == null || candidateSubscriptionId < 0) {
            return true
        }
        return candidateSubscriptionId == expectedSubscriptionId
    }

    fun resolveSenderAddress(providerFrom: String?, notificationFrom: String, ownerPhoneNumber: String = ""): String {
        val cleanProvider = cleanAddress(providerFrom)
        val cleanNotification = cleanAddress(notificationFrom)

        if (cleanNotification.startsWith("+") && cleanProvider.isNotBlank() && phoneNumbersMatch(cleanNotification, cleanProvider, ownerPhoneNumber)) {
            return cleanNotification
        }
        if (cleanProvider.isNotBlank()) {
            return cleanProvider
        }
        return cleanNotification
    }

    fun cleanAddress(raw: String?): String {
        val trimmed = raw?.trim() ?: return ""
        if (trimmed.isEmpty() || trimmed.equals(PduHeaders.FROM_INSERT_ADDRESS_TOKEN_STR, ignoreCase = true)) {
            return ""
        }
        val typeIndex = trimmed.indexOf("/TYPE=", ignoreCase = true)
        return if (typeIndex >= 0) trimmed.substring(0, typeIndex).trim() else trimmed
    }

    fun phoneNumbersMatch(a: String?, b: String?, ownerPhoneNumber: String = ""): Boolean {
        val cleanA = cleanAddress(a)
        val cleanB = cleanAddress(b)
        if (cleanA.isEmpty() || cleanB.isEmpty()) {
            return false
        }
        if (cleanA.equals(cleanB, ignoreCase = true)) {
            return true
        }
        // Email addresses and alphanumeric sender IDs must match exactly, never by stripped digits.
        if (cleanA.contains('@') || cleanB.contains('@') ||
            cleanA.any { it.isLetter() } || cleanB.any { it.isLetter() }
        ) {
            return false
        }

        val phoneUtil = PhoneNumberUtil.getInstance()
        val defaultRegion = resolveRegionFromOwner(phoneUtil, ownerPhoneNumber)
        val parsedMatch = tryLibPhoneNumberMatch(phoneUtil, cleanA, cleanB, defaultRegion)
        if (parsedMatch != null) {
            return parsedMatch
        }

        val digitsA = cleanA.filter { it.isDigit() }
        val digitsB = cleanB.filter { it.isDigit() }
        if (digitsA.isEmpty() || digitsB.isEmpty()) {
            return false
        }
        if (digitsA == digitsB) {
            return true
        }
        val minLen = minOf(digitsA.length, digitsB.length)
        if (minLen < 7) {
            return false
        }
        return digitsA.endsWith(digitsB) || digitsB.endsWith(digitsA)
    }

    private fun resolveRegionFromOwner(phoneUtil: PhoneNumberUtil, ownerPhoneNumber: String): String? {
        val cleanOwner = cleanAddress(ownerPhoneNumber)
        if (!cleanOwner.startsWith("+")) {
            return null
        }
        return try {
            val parsed = phoneUtil.parse(cleanOwner, null)
            phoneUtil.getRegionCodeForNumber(parsed)?.takeIf { it != "ZZ" }
        } catch (_: Exception) {
            null
        }
    }

    private fun tryLibPhoneNumberMatch(
        phoneUtil: PhoneNumberUtil,
        a: String,
        b: String,
        defaultRegion: String?
    ): Boolean? {
        return try {
            val matchType = if (defaultRegion != null) {
                val parsedA = phoneUtil.parse(a, defaultRegion)
                val parsedB = phoneUtil.parse(b, defaultRegion)
                phoneUtil.isNumberMatch(parsedA, parsedB)
            } else {
                phoneUtil.isNumberMatch(a, b)
            }
            when (matchType) {
                PhoneNumberUtil.MatchType.EXACT_MATCH,
                PhoneNumberUtil.MatchType.NSN_MATCH -> true
                PhoneNumberUtil.MatchType.SHORT_NSN_MATCH -> {
                    val digitsA = a.filter { it.isDigit() }
                    val digitsB = b.filter { it.isDigit() }
                    minOf(digitsA.length, digitsB.length) >= 7
                }
                PhoneNumberUtil.MatchType.NO_MATCH -> false
                PhoneNumberUtil.MatchType.NOT_A_NUMBER -> null
            }
        } catch (_: Exception) {
            null
        }
    }

    fun buildUniqueWorkName(
        sim: String,
        subscriptionId: Int,
        transactionId: String,
        contentLocation: String,
        receivedAtMillis: Long
    ): String {
        val scope = "${sim}_sub$subscriptionId"
        val trimmedTr = transactionId.trim()
        val trimmedLoc = contentLocation.trim()
        return when {
            trimmedTr.isNotBlank() || trimmedLoc.isNotBlank() -> {
                val digest = sha256Hex("$scope|$trimmedTr|$trimmedLoc").take(24)
                "mms_${scope}_$digest"
            }
            else -> "mms_${scope}_ts_$receivedAtMillis"
        }
    }

    private fun sha256Hex(value: String): String {
        val bytes = MessageDigest.getInstance("SHA-256").digest(value.toByteArray(Charsets.UTF_8))
        return bytes.joinToString("") { "%02x".format(it) }
    }

    private fun resolveAttachmentName(part: MmsPartInput, contentType: String, index: Int): String {
        val extension = contentTypeExtensions[contentType] ?: ".bin"
        val raw = listOf(part.name, part.fileName, part.contentLocation, part.contentId)
            .firstOrNull { !it.isNullOrBlank() }
            ?.trim()
            ?.removePrefix("<")
            ?.removeSuffix(">")
            ?.replace("|", "_")
            ?.trim()

        if (raw.isNullOrBlank()) {
            return "attachment_$index$extension"
        }
        return raw
    }
}
