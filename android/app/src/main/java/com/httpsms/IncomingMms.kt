package com.httpsms

import android.app.Activity
import android.app.PendingIntent
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.net.Uri
import android.os.Build
import android.telephony.SmsManager
import androidx.core.content.FileProvider
import androidx.work.ExistingWorkPolicy
import androidx.work.OneTimeWorkRequestBuilder
import androidx.work.WorkManager
import androidx.work.Worker
import androidx.work.WorkerParameters
import androidx.work.workDataOf
import com.google.android.mms.pdu_alt.AcknowledgeInd
import com.google.android.mms.pdu_alt.GenericPdu
import com.google.android.mms.pdu_alt.NotifyRespInd
import com.google.android.mms.pdu_alt.PduComposer
import com.google.android.mms.pdu_alt.PduHeaders
import com.google.android.mms.pdu_alt.RetrieveConf
import java.io.File
import java.util.UUID
import java.util.concurrent.TimeUnit

internal fun acceptDownload(success: Boolean, size: Long) = success && size in 1..8L * 1024 * 1024

internal fun downloadLocation(location: String, transaction: String, append: Boolean) =
    if (append && location.endsWith('=')) location + transaction else location

internal fun responseTarget(notifyWapMmsc: Boolean, location: String): String? =
    if (notifyWapMmsc) location else null

internal enum class ReplyType { RETRIEVED, DEFERRED, ACKNOWLEDGE }
internal class CarrierReply(val type: ReplyType, val transaction: ByteArray)

internal fun carrierReply(notification: ByteArray?, response: ByteArray?, manual: Boolean, success: Boolean): CarrierReply? {
    val transaction = (if (manual) response else notification)?.takeIf { it.isNotEmpty() } ?: return null
    val type = when {
        manual && !success -> return null
        manual -> ReplyType.ACKNOWLEDGE
        success -> ReplyType.RETRIEVED
        else -> ReplyType.DEFERRED
    }
    return CarrierReply(type, transaction)
}

internal enum class DownloadStep { PAUSE, STORE, DOWNLOAD, FAIL }

internal fun downloadStep(access: Boolean, ready: Boolean, action: String) = when {
    !access -> DownloadStep.PAUSE
    ready -> DownloadStep.STORE
    action == "start" -> DownloadStep.DOWNLOAD
    else -> DownloadStep.FAIL
}

internal fun discardResponse(valid: Boolean, location: String?) = !valid && !location.isNullOrBlank()

internal fun scheduleDownload(
    request: Download,
    persist: ((Download) -> Unit)?,
    enqueue: (Download) -> Unit,
    queued: (Download) -> Unit
): Boolean {
    persist?.invoke(request)
    return try {
        enqueue(request)
        queued(request)
        true
    } catch (_: Exception) {
        // The action stays in SQLite until WorkManager confirms its own durable commit.
        false
    }
}

class IncomingMms : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        val id = intent.getLongExtra("id", -1)
        val token = intent.data?.lastPathSegment ?: return
        if (intent.action == "com.httpsms.MMS_RESPONSE") {
            replyFile(context, token).delete()
            return
        }
        val success = resultCode == Activity.RESULT_OK
        val pending = goAsync()
        Thread {
            try {
                result(context, id, token, success)
            } finally {
                pending.finish()
            }
        }.start()
    }

    companion object {
        private fun file(context: Context, token: String, suffix: String = "") =
            File(File(context.filesDir, "mms_download").apply { mkdirs() }, token + suffix)

        @Synchronized
        private fun result(context: Context, id: Long, token: String, success: Boolean) {
            val ledger = MessageLedger.get(context)
            val request = ledger.download(id) ?: return
            if (request.token != token) return
            val temp = file(context, token)
            val ready = acceptDownload(success, temp.length()) && temp.renameTo(file(context, token, ".ready"))
            val completion = request.copy(action = if (ready) "complete" else "fail")
            dispatch(context, completion)
        }

        @Synchronized
        internal fun receive(
            context: Context, digest: String, id: Long, now: Long, session: String?, data: ByteArray, pdu: GenericPdu
        ) {
            val request = Download(id, checkNotNull(MessageStore.identity(context, true, id)),
                digest, session, now)
            val row = checkNotNull(MessageStore.get(context, true, id, request.stamp))
            check(!row.outgoing && row.pending)
            val from = MmsParser.cleanAddress(pdu.from?.string)
            if (from.isNotBlank() && row.address.isBlank()) MmsStorage.address(context, id, PduHeaders.FROM, from)
            if (pdu is RetrieveConf) file(context, request.token, ".ready").outputStream().use {
                it.write(data)
                it.fd.sync()
            }
            MessageLedger.get(context).register(digest, request)
            dispatch(context, request, persisted = true)
        }

        private fun dispatch(context: Context, request: Download, persisted: Boolean = false): Boolean {
            val ledger = MessageLedger.get(context)
            return scheduleDownload(request, if (persisted) null else { item -> ledger.save(item) },
                { enqueue(context, it, checkNotNull(it.action)) }, ledger::clearAction)
        }

        @Synchronized
        internal fun reconcile(context: Context) {
            if (!context.localAccess()) return
            val ledger = MessageLedger.get(context)
            for (request in ledger.outstanding()) {
                if (dispatch(context, request, persisted = true)) continue
                // A persistent scheduler failure must leave a user-retryable row, not a spinner.
                val row = MessageStore.get(context, true, request.id, request.stamp)
                if (row != null && row.pending && !row.outgoing) {
                    fail(context, request.id)
                    respond(context, request, row.subscriptionId, null)
                }
                ledger.clearAction(request)
            }
        }

        private fun fail(context: Context, id: Long) {
            MmsStorage.status(context, id, true)
            MessageStore.get(context, true, id)?.let { runCatching { MessageAlerts.show(context, it) } }
        }

        internal fun cleanup(context: Context, request: Download) {
            MessageLedger.get(context).finish(request)
            file(context, request.token).delete()
            file(context, request.token, ".ready").delete()
        }

        @Synchronized
        fun retry(context: Context, id: Long) {
            if (!context.localAccess()) return
            val ledger = MessageLedger.get(context)
            val old = ledger.download(id) ?: return
            val row = MessageStore.get(context, true, id, old.stamp) ?: return
            if (row.outgoing || !row.failed) return
            val token = if (file(context, old.token, ".ready").exists()) old.token else UUID.randomUUID().toString()
            val request = old.copy(token = token, action = "start", manual = true, completion = null)
            ledger.save(request)
            MmsStorage.status(context, id, false)
            if (!dispatch(context, request, persisted = true)) fail(context, id)
        }

        private fun enqueue(context: Context, request: Download, action: String) {
            val work = OneTimeWorkRequestBuilder<DownloadWorker>()
                .setInputData(workDataOf("id" to request.id, "token" to request.token, "action" to action))
            if (action == "timeout" || action == "replyCleanup") work.setInitialDelay(10, TimeUnit.MINUTES)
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

        private fun replyFile(context: Context, token: String) = File(context.cacheDir, "mms_attachments/$token")

        private fun respond(context: Context, request: Download, sub: Int, response: RetrieveConf?) {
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
                val callback = Intent(context, IncomingMms::class.java).setData(uri).setAction("com.httpsms.MMS_RESPONSE")
                val sent = PendingIntent.getBroadcast(context, 0, callback,
                    PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_ONE_SHOT)
                enqueue(context, request.copy(token = token), "replyCleanup")
                temp.parentFile?.mkdirs()
                temp.writeBytes(checkNotNull(PduComposer(context, pdu).make()))
                check(context.localAccess())
                sms.sendMultimediaMessage(context, uri, target, null, sent)
            }
        }

        private fun start(context: Context, request: Download, sub: Int) {
            val sms = carrier(context, sub)
            val location = location(context, request.id, sms)
            val file = file(context, request.token)
            val uri = FileProvider.getUriForFile(context, "${context.packageName}.fileprovider", file)
            val intent = Intent(context, IncomingMms::class.java).setData(uri).putExtra("id", request.id)
            val callback = PendingIntent.getBroadcast(context, 0, intent,
                PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_ONE_SHOT)
            enqueue(context, request, "timeout")
            if (!file.createNewFile()) return
            check(context.localAccess())
            sms.downloadMultimediaMessage(context, location, uri, null, callback)
        }

        @Synchronized
        internal fun run(context: Context, id: Long, token: String, action: String): Boolean {
            if (action == "replyCleanup") {
                replyFile(context, token).delete()
                return true
            }
            val ledger = MessageLedger.get(context)
            val request = ledger.download(id) ?: return true
            if (request.token != token) return true
            val temp = file(context, token)
            val ready = file(context, token, ".ready")
            val step = downloadStep(context.localAccess(), ready.exists(), action)
            if (step == DownloadStep.PAUSE) return false
            val current = MessageStore.identity(context, true, id)
            if (request.completed(current)) {
                val row = MessageStore.get(context, true, id, current) ?: return false
                val pdu = if (acceptDownload(ready.exists(), ready.length()))
                    MmsParser.decode(ready.readBytes()) as? RetrieveConf else null
                if (pdu != null) respond(context, request, row.subscriptionId, pdu)
                LocalDelivery.delivered(context, true, id, request.received, request.session)
                cleanup(context, request)
                return true
            }
            if (!request.matches(token, current)) {
                cleanup(context, request)
                return true
            }
            val row = MessageStore.get(context, true, id) ?: return true
            if (row.failed || !row.pending || row.outgoing) return true
            var valid = false
            try {
                if (step == DownloadStep.DOWNLOAD) {
                    start(context, request, row.subscriptionId)
                    return true
                }
                check(acceptDownload(step == DownloadStep.STORE, ready.length()))
                val pdu = MmsParser.decode(ready.readBytes()) as? RetrieveConf ?: error("Invalid carrier response")
                check(pdu.retrieveStatus == 0 || pdu.retrieveStatus == 128)
                valid = true
                MmsStorage.complete(context, row, request, pdu, ready.length())
                respond(context, request, row.subscriptionId, pdu)
            } catch (_: Exception) {
                if (!context.localAccess()) return false
                temp.delete()
                if (ready.exists() && discardResponse(valid, MmsStorage.location(context, id))) ready.delete()
                fail(context, id)
                respond(context, request, row.subscriptionId, null)
                return true
            }
            LocalDelivery.delivered(context, true, id, request.received, request.session)
            cleanup(context, request)
            return true
        }
    }
}

class DownloadWorker(context: Context, params: WorkerParameters) : Worker(context, params) {
    override fun doWork(): Result {
        return try {
            val done = IncomingMms.run(applicationContext, inputData.getLong("id", -1),
                inputData.getString("token") ?: return Result.failure(),
                inputData.getString("action") ?: return Result.failure())
            if (done) Result.success() else Result.retry()
        } catch (_: Exception) {
            if (runAttemptCount < 4) Result.retry() else Result.failure()
        }
    }
}
