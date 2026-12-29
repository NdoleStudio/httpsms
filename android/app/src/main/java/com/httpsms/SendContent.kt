package com.httpsms

import kotlin.math.roundToInt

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
