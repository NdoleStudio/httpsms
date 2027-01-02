package com.httpsms

import android.net.Uri
import java.nio.ByteBuffer
import java.security.MessageDigest
import java.util.Base64
import java.util.concurrent.TimeUnit

internal val sendTimeout = TimeUnit.MINUTES.toMillis(30)

internal fun LocalMessage.unconfirmedAt(now: Long) = outgoing && pending && now - date >= sendTimeout

internal data class LocalMessage(
    val id: Long,
    val mms: Boolean,
    val threadId: Long,
    val address: String,
    val text: String,
    val date: Long,
    val outgoing: Boolean,
    val read: Boolean,
    val subscriptionId: Int,
    val cloud: Boolean,
    val failed: Boolean,
    val pending: Boolean,
    val pictures: List<Uri>,
    val group: Boolean = false,
    val retryable: Boolean = false
)

internal fun key(mms: Boolean, id: Long) = "${if (mms) "mms" else "sms"}:$id"

internal fun notificationReceipt(sub: Int, transaction: String, location: String, pdu: ByteArray): String =
    if (location.isBlank()) receipt(true, sub, listOf(pdu))
    else receipt(true, sub, listOf(transaction.toByteArray(), location.toByteArray()))

internal fun receipt(mms: Boolean, subscription: Int, parts: List<ByteArray>): String {
    val digest = MessageDigest.getInstance("SHA-256")
    digest.update(key(mms, subscription.toLong()).toByteArray())
    for (part in parts) {
        digest.update(ByteBuffer.allocate(4).putInt(part.size).array())
        digest.update(part)
    }
    return Base64.getUrlEncoder().withoutPadding().encodeToString(digest.digest())
}

internal data class Origin(val stamp: String, val cloud: Boolean = false) {
    fun badge(current: String) = cloud && current == stamp
    fun after(result: ReceiveResult) = copy(cloud = cloud || result == ReceiveResult.SUCCESS)
}

internal data class ForwardTicket(val session: String, val sub: Int, val observer: Boolean) {
    fun valid(current: String?, registered: Int?, play: Boolean, default: Boolean, enabled: Boolean) =
        AccessPolicy.sameSession(session, current) && sub >= 0 && registered == sub && enabled &&
            if (observer) !play && !default else default
}

internal fun MmsInboxCandidate.newDelivery(sub: Int, received: Long, observerConsent: Long? = null): Boolean {
    val cutoff = if (observerConsent == null) received / 1000
        else MmsParser.computePreNotificationCutoffSeconds(received, observerConsent)
    return subscriptionId == sub && dateSeconds >= cutoff
}

internal fun conversations(messages: List<LocalMessage>, limit: Int): List<LocalMessage> =
    messages.groupBy { it.threadId }.values.map { rows ->
        rows.maxBy { it.date }.copy(read = rows.all { it.read })
    }.sortedByDescending { it.date }.take(limit)

internal fun groupRecipients(outgoing: Boolean, to: List<String>, cc: List<String>) =
    (to + cc).distinct().size > 1 || (!outgoing && cc.isNotEmpty())
