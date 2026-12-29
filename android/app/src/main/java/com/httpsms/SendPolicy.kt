package com.httpsms

import android.content.Context
import java.time.OffsetDateTime
import kotlin.math.roundToInt

internal fun outgoingSubscription(active: Collection<Int>, selected: Int?, preferred: Int): Int? {
    if (active.any { it < 0 } || active.distinct().size != active.size) return null
    if (selected != null) return selected.takeIf { it in active }
    return preferred.takeIf { it in active } ?: active.singleOrNull()
}

internal fun destination(address: String) = address.filterNot { it in " ()-." }
    .takeIf { it.matches(Regex("\\+?[0-9]{1,20}")) }

internal fun freshPush(sentAt: Long, start: Long) = sentAt > 0 && sentAt >= start

internal fun freshRequest(request: String, start: Long) =
    runCatching { OffsetDateTime.parse(request).toInstant().toEpochMilli() >= start }.getOrDefault(false)

internal fun pruneSends(now: Long, stored: SessionStamp?, delete: (Long, String) -> Unit) {
    // A scheduled request can still be valid after the local callback window, even after a SIM pause.
    delete(now - Constants.PENDING_MMS_TTL_MS, stored?.id.orEmpty())
}

internal fun recoverReports(
    session: String, records: List<SendRecord>, allowed: (SendTicket) -> Boolean, enqueue: (SendRecord) -> Unit
) {
    for (record in records) {
        val ticket = record.ticket ?: continue
        if (ticket.session == session && record.nextEvent() != null && allowed(ticket)) enqueue(record)
    }
}

// FCM contains only the message ID. Snapshot both eligible subscriptions until the lookup resolves the SIM.
internal data class SendPush(val session: String, val time: Long, val first: Int, val second: Int) {
    fun eligible(current: String?, start: Long, sim1: Int?, sim2: Int?) =
        AccessPolicy.sameSession(session, current) && freshPush(time, start) &&
            (first >= 0 && first == sim1 || second >= 0 && second == sim2)

    fun ticket(id: String, sim: String, current: Int?): SendTicket? {
        val sub = when (sim) {
            Constants.SIM1 -> first
            Constants.SIM2 -> second
            else -> return null
        }
        return SendTicket(session, id, sim, sub, time).takeIf { sub >= 0 && sub == current }
    }
}

internal enum class ReportAccess { READY, PAUSED, REVOKED }

internal data class SendTicket(val session: String, val id: String, val sim: String, val sub: Int, val issued: Long = 0) {
    fun valid(current: String?, registered: Int?, enabled: Boolean) =
        AccessPolicy.sameSession(session, current) && sub >= 0 && sub == registered && enabled

    fun access(stored: String?, current: String?, registered: Int?, enabled: Boolean, since: Long) = when {
        !valid(stored, registered, enabled) || issued < since -> ReportAccess.REVOKED
        current == null -> ReportAccess.PAUSED
        current != session -> ReportAccess.REVOKED
        else -> ReportAccess.READY
    }

    fun access(context: Context) = synchronized(CloudSession) {
        val current = CloudSession.id(context)
        val slot = if (sim == Constants.SIM1) 0 else 1
        access(Settings.session(context)?.id, current, Settings.registered(context)[slot],
            Settings.getActiveStatus(context, sim), Settings.since(context, sim, GatewayFeature.ACTIVE))
    }

    fun allowed(context: Context) = access(context) == ReportAccess.READY
}

internal fun dispatchSend(
    local: Boolean, allowed: () -> Boolean, reserve: () -> Boolean, insert: () -> Long, send: () -> Unit
): Long {
    check(allowed())
    if (!reserve()) return -1
    check(allowed())
    val thread = if (local) insert() else -1L
    check(allowed())
    send()
    return thread
}

internal fun outgoingStamp(sub: Int, address: String, text: String) =
    receipt(false, sub, listOf(address.toByteArray(), text.toByteArray()))

internal data class OutboxPreparation(val date: Long, val sub: Int, val stamp: String) {
    fun matches(time: Long, subscription: Int, address: String, text: String) =
        date == time && sub == subscription && stamp == outgoingStamp(subscription, address, text)
}

internal data class SendRecord(
    val token: String, val mms: Boolean, val ticket: SendTicket?, val progress: SendProgress,
    val row: Long = -1, val stamp: String? = null, val reported: Int = 0, val applied: Int = 0,
    val preparation: OutboxPreparation? = null
) {
    fun interruptedBeforeHandoff() = preparation != null && progress.sentAt == 0L

    fun nextEvent() = if (ticket == null) null else progress.events().getOrNull(reported)

    fun report(allowed: () -> Boolean, send: (SendEvent) -> Boolean, acknowledge: (Int) -> Unit): Boolean {
        if (ticket == null) return true
        for ((index, event) in progress.events().withIndex()) {
            if (index < reported) continue
            if (!allowed()) return true
            if (!send(event)) return !allowed()
            acknowledge(index + 1)
        }
        return true
    }

    fun providerBox(current: String?): Int? = when {
        stamp == null || stamp != current || progress.sentAt == 0L -> null
        progress.sentSuccessfully -> 2
        else -> 5
    }
}

internal data class MediaPart(val type: String, val name: String, val data: ByteArray)
internal data class SendContent(val text: String, val media: List<MediaPart>)

internal fun apiContent(
    content: String, encrypted: Boolean, key: String?, urls: List<String>,
    download: (String) -> Pair<String, ByteArray>
): SendContent {
    require(urls.size <= Constants.MAX_MMS_ATTACHMENT_COUNT)
    // The API encrypted flag covers the text/caption, not the bytes at the signed URLs.
    val text = if (encrypted && content.isNotEmpty()) {
        require(!key.isNullOrEmpty())
        Encrypter.decrypt(key, content)
    } else content
    return SendContent(text, urls.mapIndexed { index, url ->
        val (type, data) = download(url)
        require(data.isNotEmpty() && data.size <= Constants.MAX_MMS_ATTACHMENT_SIZE)
        val name = url.substringBefore('?').substringBefore('#').substringAfterLast('/')
            .takeIf { it.contains('.') } ?: "attachment.${type.substringAfterLast('/')}"
        MediaPart(type, "${index}_" + name.takeLast(100).replace(Regex("[^a-zA-Z0-9._-]"), "_"), data)
    })
}

internal fun pictureDimensions(width: Int, height: Int, maxWidth: Int, maxHeight: Int): Pair<Int, Int> {
    val scale = minOf(1.0, maxWidth.toDouble() / width, maxHeight.toDouble() / height)
    return (width * scale).roundToInt().coerceAtLeast(1) to (height * scale).roundToInt().coerceAtLeast(1)
}

internal fun allSent(parts: List<Boolean>) = parts.isNotEmpty() && parts.all { it }

internal fun deliverySuccess(ok: Boolean, status: Int?, format: String?): Boolean? = when {
    !ok -> false
    status == null -> null
    // Android encodes the CDMA error class in bits 25–24 and the bearer status in bits 23–16.
    format == "3gpp2" -> when ((status ushr 24) and 3) {
        3 -> false
        0 -> when ((status ushr 16) and 0xff) {
            2 -> true
            3 -> false
            else -> null // Accepted by the network, not confirmed by the handset.
        }
        else -> null
    }
    format != "3gpp" -> null
    status == 0 -> true
    status in 0x40..0x7f -> false
    else -> null // Includes forwarded without confirmation and SMSC still attempting delivery.
}

internal data class SendEvent(val name: String, val time: Long, val reason: String? = null)

/** Each position represents one carrier part: '?' waiting, '+' success, '-' failure. */
internal data class SendProgress(
    val sent: String, val delivery: String, val sentAt: Long = 0, val deliveryAt: Long = 0,
    val reason: String? = null
) {
    companion object {
        fun start(parts: Int): SendProgress {
            require(parts > 0)
            return SendProgress("?".repeat(parts), "?".repeat(parts))
        }
    }

    val sentSuccessfully get() = allSent(sent.map { it == '+' })

    fun record(index: Int, report: Boolean, success: Boolean, now: Long, error: String = "SEND_FAILED"): SendProgress {
        val current = if (report) delivery else sent
        if ('-' in sent || '-' in current || current.getOrNull(index) != '?') return this
        val next = current.replaceRange(index, index + 1, if (success) "+" else "-")
        val finished = if (!success || '?' !in next) now else 0L
        return if (report) copy(delivery = next, deliveryAt = finished)
        else copy(sent = next, sentAt = finished, reason = error.takeUnless { success })
    }

    fun events(): List<SendEvent> {
        if ('-' in sent) return listOf(SendEvent("FAILED", sentAt, reason))
        if (!sentSuccessfully) return emptyList()
        val sentEvent = SendEvent("SENT", sentAt)
        val time = maxOf(sentAt, deliveryAt)
        return when {
            '-' in delivery -> listOf(sentEvent, SendEvent("FAILED", time, "CANNOT BE DELIVERED"))
            '?' !in delivery -> listOf(sentEvent, SendEvent("DELIVERED", time))
            else -> listOf(sentEvent)
        }
    }
}
