package com.httpsms

import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.graphics.Bitmap
import android.graphics.ImageDecoder
import android.net.Uri
import android.os.Build
import android.telephony.SmsManager
import androidx.core.content.FileProvider
import com.google.android.mms.pdu_alt.CharacterSets
import com.google.android.mms.pdu_alt.EncodedStringValue
import com.google.android.mms.pdu_alt.PduBody
import com.google.android.mms.pdu_alt.PduComposer
import com.google.android.mms.pdu_alt.PduPart
import com.google.android.mms.pdu_alt.SendReq
import java.io.ByteArrayOutputStream
import java.io.File

internal class SmsManagerService(private val context: Context, val sub: Int) {
    @Suppress("DEPRECATION")
    private val manager = if (Build.VERSION.SDK_INT >= 31) {
        context.getSystemService(SmsManager::class.java).createForSubscriptionId(sub)
    } else SmsManager.getSmsManagerForSubscriptionId(sub)

    companion object {
        fun pduFile(context: Context, token: String) =
            File(context.cacheDir, "mms_attachments/pdu_$token.dat")
    }

    private val config by lazy { manager.carrierConfigValues }
    val maxBytes get() = config.getInt(SmsManager.MMS_CONFIG_MAX_MESSAGE_SIZE).takeIf { it > 0 } ?: 300 * 1024

    fun picture(uri: Uri, text: String): MediaPart {
        require(uri.scheme == "content")
        val budget = maxBytes - text.toByteArray().size - 2048
        require(budget > 0)
        val maxWidth = config.getInt(SmsManager.MMS_CONFIG_MAX_IMAGE_WIDTH).takeIf { it > 0 } ?: 1280
        val maxHeight = config.getInt(SmsManager.MMS_CONFIG_MAX_IMAGE_HEIGHT).takeIf { it > 0 } ?: 1280
        var bitmap = ImageDecoder.decodeBitmap(ImageDecoder.createSource(context.contentResolver, uri)) { decoder, info, _ ->
            val size = pictureDimensions(info.size.width, info.size.height,
                minOf(maxWidth, 2048), minOf(maxHeight, 2048))
            decoder.setTargetSize(size.first, size.second)
            decoder.allocator = ImageDecoder.ALLOCATOR_SOFTWARE
        }
        try {
            while (true) {
                bitmap.jpegWithin(budget)?.let { return it }
                require(maxOf(bitmap.width, bitmap.height) > 32)
                val previous = bitmap
                bitmap = Bitmap.createScaledBitmap(previous, maxOf(1, previous.width / 2), maxOf(1, previous.height / 2), true)
                previous.recycle()
            }
        } finally {
            bitmap.recycle()
        }
    }

    private fun Bitmap.jpegWithin(budget: Int): MediaPart? {
        for (quality in listOf(90, 75, 60, 45)) {
            val out = ByteArrayOutputStream()
            check(compress(Bitmap.CompressFormat.JPEG, quality, out))
            if (out.size() <= budget) return MediaPart("image/jpeg", "picture.jpg", out.toByteArray())
        }
        return null
    }

    fun divide(text: String): ArrayList<String> = manager.divideMessage(text)

    fun compose(address: String, parts: List<MediaPart>, token: String): ByteArray {
        val body = PduBody()
        for (part in parts) {
            body.addPart(PduPart().apply {
                if (part.type.startsWith("text/")) setCharset(CharacterSets.UTF_8)
                contentType = part.type.toByteArray()
                name = part.name.toByteArray()
                contentId = name
                contentLocation = name
                data = part.data
            })
        }
        val request = SendReq()
        request.to = arrayOf(EncodedStringValue(address))
        request.transactionId = token.toByteArray()
        request.body = body
        return checkNotNull(PduComposer(context, request).make())
    }

    private fun callback(token: String, index: Int, kind: String): PendingIntent {
        val intent = Intent(context, SendResultReceiver::class.java).apply {
            data = Uri.parse("httpsms://result/$token/$index/$kind")
        }
        // Status PDUs and the MMSC SendConf arrive as carrier-supplied extras. Identity is fixed in data.
        val flags = when {
            kind == "sent" -> PendingIntent.FLAG_IMMUTABLE
            Build.VERSION.SDK_INT >= 31 -> PendingIntent.FLAG_MUTABLE
            else -> 0
        }
        return PendingIntent.getBroadcast(context, 0, intent, flags)
    }

    fun prepareSms(record: SendRecord, address: String, parts: ArrayList<String>): () -> Unit {
        val sent = parts.indices.mapTo(ArrayList()) { callback(record.token, it, "sent") }
        val delivery = parts.indices.mapTo(ArrayList()) { callback(record.token, it, "delivery") }
        return {
            if (parts.size == 1) manager.sendTextMessage(address, null, parts.single(), sent.single(), delivery.single())
            else manager.sendMultipartTextMessage(address, null, parts, sent, delivery)
        }
    }

    fun prepareMms(record: SendRecord): () -> Unit {
        val uri = FileProvider.getUriForFile(context, "${context.packageName}.fileprovider", pduFile(context, record.token))
        val sent = callback(record.token, 0, "mms")
        return { manager.sendMultimediaMessage(context, uri, null, null, sent) }
    }
}
