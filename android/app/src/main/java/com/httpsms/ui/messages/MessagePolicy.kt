package com.httpsms.ui.messages

import android.net.Uri
import com.httpsms.LocalMessage
import com.httpsms.R
import com.httpsms.destination
import com.httpsms.outgoingSubscription

internal enum class Setup {
    Unsupported, Unavailable, Role, Permissions, Ready;

    fun cloudOnly(play: Boolean) = !play && (this == Role || this == Unavailable)
}

internal fun setup(hardware: Boolean, default: Boolean, granted: Boolean, roleAvailable: Boolean) = when {
    !hardware -> Setup.Unsupported
    !default -> if (roleAvailable) Setup.Role else Setup.Unavailable
    !granted -> Setup.Permissions
    else -> Setup.Ready
}

internal data class Draft(
    val address: String = "",
    val text: String = "",
    val picture: Uri? = null,
    val selected: Int? = null
) {
    fun canSend(sim: Int?) = sim != null && destination(address) != null && (text.isNotBlank() || picture != null)
}

internal fun sendingSim(active: Collection<Int>, selected: Int?, thread: Int?, system: Int) =
    outgoingSubscription(active, selected, thread?.takeIf { it in active } ?: system)

internal fun LocalMessage.badgeLabel() = when {
    !cloud -> null
    !outgoing -> R.string.forwarded_to_cloud
    failed || pending -> R.string.api_origin
    else -> R.string.sent_via_api
}

internal fun LocalMessage.canDownloadAgain() = retryable && failed && !pending && !outgoing && mms

internal fun List<LocalMessage>.canReply() =
    none { it.group } && lastOrNull()?.address?.let(::destination) != null

internal fun List<LocalMessage>.replyDraft(draft: Draft): Draft? {
    if (!canReply()) return null
    val address = last().address
    if (draft.address.isEmpty()) return draft.copy(address = address)
    return draft.takeIf { destination(it.address) == destination(address) }
}

internal fun senderName(address: String, allowed: Boolean, lookup: () -> String?): String {
    if (!allowed || destination(address) == null) return address
    return runCatching { lookup() }.getOrNull()?.takeIf { it.isNotBlank() } ?: address
}

internal fun LocalMessage.retryDraft(): Draft? {
    if (!retryable || !failed || pending) return null
    if (!outgoing || cloud || group) return null
    if (destination(address) == null) return null
    if (mms && pictures.size != 1) return null
    return Draft(address, text, pictures.singleOrNull(), subscriptionId)
}
