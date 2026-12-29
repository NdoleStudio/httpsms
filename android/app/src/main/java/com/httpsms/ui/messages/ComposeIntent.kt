package com.httpsms.ui.messages

import com.httpsms.destination
import java.net.URLDecoder

private fun decode(value: String) = runCatching {
    URLDecoder.decode(value.replace("+", "%2B"), "UTF-8")
}.getOrNull()

internal fun recipient(uri: String): String? {
    if (uri.substringBefore(':') !in listOf("sms", "smsto", "mms", "mmsto")) return null
    val address = uri.substringAfter(':').substringBefore('?').substringBefore('#')
    return decode(address)?.let(::destination)
}

internal fun externalDraft(uri: String, extra: String?): Draft {
    val body = uri.substringBefore('#').substringAfter('?', "").split('&')
        .firstOrNull { it.startsWith("body=") }?.substringAfter('=')?.let(::decode)
    return Draft(recipient(uri).orEmpty(), extra ?: body.orEmpty())
}
