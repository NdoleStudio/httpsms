package com.httpsms

import com.beust.klaxon.Klaxon
import com.google.android.mms.pdu_alt.CharacterSets
import com.google.android.mms.pdu_alt.NotificationInd
import com.google.android.mms.pdu_alt.PduHeaders
import com.google.android.mms.pdu_alt.PduParser
import com.google.android.mms.pdu_alt.RetrieveConf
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

data class PendingMmsRecord(
    val sim: String,
    val to: String,
    val from: String,
    val timestamp: String,
    val transactionId: String,
    val contentLocation: String,
    val subscriptionId: Int,
    val maxExistingMmsId: Long,
    val receivedAtMillis: Long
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

            if (totalAttachmentSize + size > Constants.MAX_MMS_TOTAL_ATTACHMENT_SIZE) {
                Timber.w("Skipping MMS attachment at index [$index]: total size [${totalAttachmentSize + size}] exceeds maximum [${Constants.MAX_MMS_TOTAL_ATTACHMENT_SIZE}]")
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
        }

        return MmsContentResult(
            content = textParts.joinToString("\n"),
            attachments = attachments,
            hasReadError = hasReadError
        )
    }

    fun selectMatchingCandidate(
        candidates: List<MmsInboxCandidate>,
        transactionId: String,
        contentLocation: String,
        expectedFrom: String,
        expectedSubscriptionId: Int = -1,
        maxExistingMmsId: Long,
        receivedAtMillis: Long,
        processedIds: Set<Long>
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
                if (maxExistingMmsId >= 0L) {
                    candidate.id > maxExistingMmsId
                } else {
                    candidate.dateSeconds >= minDateSeconds
                }
            }
            .sortedBy { it.id }

        if (newlyInserted.isEmpty()) {
            return null
        }

        return newlyInserted.firstOrNull { candidate ->
            val candidateFrom = cleanAddress(candidate.from)
            candidateFrom.isNotBlank() && phoneNumbersMatch(cleanExpectedFrom, candidateFrom)
        }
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

    fun resolveSenderAddress(providerFrom: String?, notificationFrom: String): String {
        val cleanProvider = cleanAddress(providerFrom)
        val cleanNotification = cleanAddress(notificationFrom)

        if (cleanNotification.startsWith("+") && cleanProvider.isNotBlank() && phoneNumbersMatch(cleanNotification, cleanProvider)) {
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

    fun phoneNumbersMatch(a: String?, b: String?): Boolean {
        val cleanA = cleanAddress(a)
        val cleanB = cleanAddress(b)
        if (cleanA.isEmpty() || cleanB.isEmpty()) {
            return false
        }
        if (cleanA.equals(cleanB, ignoreCase = true)) {
            return true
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
