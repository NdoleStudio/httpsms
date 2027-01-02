package com.httpsms

import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.net.Uri
import android.os.Build
import android.telephony.SmsManager
import androidx.core.content.FileProvider
import androidx.work.ExistingWorkPolicy
import androidx.work.OneTimeWorkRequestBuilder
import androidx.work.WorkManager
import androidx.work.workDataOf
import com.google.android.mms.pdu_alt.AcknowledgeInd
import com.google.android.mms.pdu_alt.NotifyRespInd
import com.google.android.mms.pdu_alt.PduComposer
import com.google.android.mms.pdu_alt.PduHeaders
import com.google.android.mms.pdu_alt.RetrieveConf
import java.io.File
import java.util.UUID
import java.util.concurrent.TimeUnit

internal const val REPLY_CLEANUP = "replyCleanup"
internal const val MMS_RESPONSE = "com.httpsms.MMS_RESPONSE"
private const val DOWNLOAD_TIMEOUT = "timeout"

internal fun enqueueMms(context: Context, request: Download, action: String) {
    val work = OneTimeWorkRequestBuilder<DownloadWorker>()
        .setInputData(workDataOf("id" to request.id, "token" to request.token, "action" to action))
    if (action == DOWNLOAD_TIMEOUT || action == REPLY_CLEANUP) work.setInitialDelay(10, TimeUnit.MINUTES)
    WorkManager.getInstance(context).enqueueUniqueWork(
        "mms.${request.token}.$action", ExistingWorkPolicy.KEEP, work.build()
    ).result.get()
}

@Suppress("DEPRECATION")
private fun carrier(context: Context, sub: Int): SmsManager {
    require(sub >= 0 && SmsAccess.subscriptions(context)?.containsValue(sub) == true)
    return if (Build.VERSION.SDK_INT >= 31) {
        context.getSystemService(SmsManager::class.java).createForSubscriptionId(sub)
    } else SmsManager.getSmsManagerForSubscriptionId(sub)
}

private fun location(context: Context, id: Long, sms: SmsManager): String {
    val location = checkNotNull(MmsStorage.location(context, id))
    require(Uri.parse(location).scheme in listOf("http", "https"))
    return downloadLocation(location, MmsStorage.transaction(context, id)?.toString(Charsets.ISO_8859_1).orEmpty(),
        sms.carrierConfigValues.getBoolean(SmsManager.MMS_CONFIG_APPEND_TRANSACTION_ID))
}

internal fun replyFile(context: Context, token: String) = File(context.cacheDir, "mms_attachments/$token")

internal fun respondToCarrier(context: Context, request: Download, sub: Int, response: RetrieveConf?) {
    // Inline RetrieveConf has no notification to answer. A response failure must not undo delivery.
    runCatching {
        if (!context.localAccess() || MmsStorage.location(context, request.id).isNullOrBlank()) return
        val reply = carrierReply(MmsStorage.transaction(context, request.id), response?.transactionId,
            request.manual, response != null) ?: return
        val sms = carrier(context, sub)
        val version = PduHeaders.CURRENT_MMS_VERSION
        val pdu = when (reply.type) {
            ReplyType.RETRIEVED -> NotifyRespInd(version, reply.transaction, PduHeaders.STATUS_RETRIEVED)
            ReplyType.DEFERRED -> NotifyRespInd(version, reply.transaction, PduHeaders.STATUS_DEFERRED)
            ReplyType.ACKNOWLEDGE -> AcknowledgeInd(version, reply.transaction)
        }
        val target = responseTarget(sms.carrierConfigValues.getBoolean(SmsManager.MMS_CONFIG_NOTIFY_WAP_MMSC_ENABLED),
            location(context, request.id, sms))
        val token = "reply_${UUID.randomUUID()}"
        val temp = replyFile(context, token)
        val uri = FileProvider.getUriForFile(context, "${context.packageName}.fileprovider", temp)
        val callback = Intent(context, IncomingMms::class.java).setData(uri).setAction(MMS_RESPONSE)
        val sent = PendingIntent.getBroadcast(context, 0, callback,
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_ONE_SHOT)
        enqueueMms(context, request.copy(token = token), REPLY_CLEANUP)
        temp.parentFile?.mkdirs()
        temp.writeBytes(checkNotNull(PduComposer(context, pdu).make()))
        check(context.localAccess())
        sms.sendMultimediaMessage(context, uri, target, null, sent)
    }
}

internal fun startDownload(context: Context, request: Download, sub: Int, file: File) {
    val sms = carrier(context, sub)
    val location = location(context, request.id, sms)
    val uri = FileProvider.getUriForFile(context, "${context.packageName}.fileprovider", file)
    val intent = Intent(context, IncomingMms::class.java).setData(uri).putExtra("id", request.id)
    val callback = PendingIntent.getBroadcast(context, 0, intent,
        PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_ONE_SHOT)
    enqueueMms(context, request, DOWNLOAD_TIMEOUT)
    if (!file.createNewFile()) return
    check(context.localAccess())
    sms.downloadMultimediaMessage(context, location, uri, null, callback)
}
