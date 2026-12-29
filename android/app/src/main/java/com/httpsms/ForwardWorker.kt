package com.httpsms

import android.content.Context
import androidx.work.Constraints
import androidx.work.ExistingWorkPolicy
import androidx.work.NetworkType
import androidx.work.OneTimeWorkRequestBuilder
import androidx.work.WorkManager
import androidx.work.Worker
import androidx.work.WorkerParameters
import androidx.work.workDataOf
import java.io.DataInputStream
import java.io.DataOutputStream
import java.io.File
import java.time.Instant
import java.util.Base64
import java.util.UUID

internal fun ForwardTicket.registeredSim(context: Context, received: Long): String? {
    val sim = when (Settings.registered(context).entries.singleOrNull { it.value == sub }?.key) {
        0 -> Constants.SIM1
        1 -> Constants.SIM2
        else -> return null
    }
    val enabled = Settings.getActiveStatus(context, sim) && Settings.isIncomingMessageEnabled(context, sim) &&
        received >= Settings.since(context, sim, GatewayFeature.INCOMING)
    return sim.takeIf {
        valid(Settings.session(context)?.id, sub, SmsAccess.play,
            SmsAccess.isDefault(context), enabled)
    }
}

internal fun ForwardTicket.sim(context: Context, received: Long) =
    registeredSim(context, received)?.takeIf { CloudSession.accepts(context, session) }

class ForwardWorker(context: Context, params: WorkerParameters) : Worker(context, params) {
    companion object {
        private fun directory(context: Context) = File(context.noBackupFilesDir, "observed")

        fun discardObservers(context: Context) {
            directory(context).deleteRecursively()
        }

        // In non-default mode there is no local provider row we own. Keep the original
        // broadcast only until this generation's network-constrained work finishes.
        internal fun observe(
            context: Context, ticket: ForwardTicket, now: Long, pdu: ByteArray?, sender: String, body: String
        ) {
            if (ticket.sim(context, now) == null) return
            val name = UUID.randomUUID().toString()
            val file = File(directory(context).apply { mkdirs() }, name)
            if (pdu != null) file.writeBytes(pdu) else DataOutputStream(file.outputStream()).use {
                it.writeUTF(sender)
                it.write(body.toByteArray())
            }
            if (ticket.sim(context, now) == null) file.delete()
            else enqueue(context, ticket, now, pdu != null, -1, name)
        }

        internal fun enqueue(
            context: Context, ticket: ForwardTicket, now: Long, mms: Boolean, id: Long, stamp: String
        ) {
            val work = OneTimeWorkRequestBuilder<ForwardWorker>()
                .setConstraints(Constraints.Builder().setRequiredNetworkType(NetworkType.CONNECTED).build())
                .setInputData(workDataOf(
                    CloudSession.KEY to ticket.session, "sub" to ticket.sub, "observer" to ticket.observer,
                    "received" to now, "mms" to mms, "id" to id, "stamp" to stamp
                )).addTag(CloudSession.TAG).build()
            WorkManager.getInstance(context).enqueueUniqueWork("forward.$stamp", ExistingWorkPolicy.KEEP, work).result.get()
        }
    }

    private val context = applicationContext
    private val now = inputData.getLong("received", 0)
    private val mms = inputData.getBoolean("mms", false)
    private val rowId = inputData.getLong("id", -1)
    private val stamp = inputData.getString("stamp").orEmpty()
    private val ticket = ForwardTicket(inputData.getString(CloudSession.KEY).orEmpty(),
        inputData.getInt("sub", -1), inputData.getBoolean("observer", false))
    private val observed = if (ticket.observer) File(directory(context), stamp) else null

    override fun doWork(): Result {
        val result = try {
            forward()
        } catch (_: Exception) {
            if (runAttemptCount < 8) Result.retry() else Result.failure()
        }
        if (result != Result.retry()) observed?.delete()
        return result
    }

    private fun forward(): Result {
        if (now < CloudSession.startedAt(context) || System.currentTimeMillis() - now > Constants.PENDING_MMS_TTL_MS) {
            return Result.success()
        }
        val sim = ticket.registeredSim(context, now) ?: return Result.success()
        if (!CloudSession.accepts(context, ticket.session)) return Result.retry()
        val owner = Settings.getPhoneNumber(context, sim)
        val payload = if (observed != null) {
            if (!observed.isFile) return Result.success()
            readObserved(sim, owner)
        } else {
            val row = MessageStore.get(context, mms, rowId, stamp) ?: return Result.success()
            if (row.outgoing || row.cloud || row.subscriptionId != ticket.sub || row.pending || row.failed) {
                return Result.success()
            }
            if (mms) lookup(sim, owner, row.address, "", "", rowId)
            else DownloadedMms(rowId, row.address, row.text, emptyList())
        } ?: return Result.retry()
        if (payload.from.isBlank() || payload.content.isEmpty() && payload.attachments.isEmpty()) return Result.success()
        val secret = Settings.getEncryptionKey(context)
        val encrypted = Settings.encryptReceivedMessages(context) && !secret.isNullOrEmpty()
        val request = ReceivedMessageRequest(
            sim, payload.from, owner, MmsParser.prepareContentForUpload(payload.content, encrypted, secret),
            encrypted, Instant.ofEpochMilli(now).toString(),
            payload.attachments.map { ReceivedAttachment(it.name, it.contentType,
                Base64.getEncoder().encodeToString(it.data)) }.ifEmpty { null }
        )
        fun permitted() = !isStopped && ticket.sim(context, now) == sim &&
            (ticket.observer || MessageStore.identity(context, mms, rowId) == stamp)
        if (!permitted()) return Result.success()
        val result = HttpSmsApiService.create(context, ticket.session, ::permitted).receiveWithResult(request)
        if (result == ReceiveResult.SUCCESS && !ticket.observer) {
            MessageLedger.get(context).remember(key(mms, rowId), Origin(stamp).after(result))
            if (context.localAccess()) MessageStore.changed(context, mms)
        }
        return when (result) {
            ReceiveResult.SUCCESS -> Result.success()
            ReceiveResult.CLIENT_ERROR -> Result.failure()
            ReceiveResult.RETRYABLE_ERROR -> if (permitted()) Result.retry() else Result.success()
        }
    }

    private fun readObserved(sim: String, owner: String): DownloadedMms? {
        val file = checkNotNull(observed)
        if (!mms) return DataInputStream(file.inputStream()).use {
            DownloadedMms(-1, it.readUTF(), String(it.readBytes(), Charsets.UTF_8), emptyList())
        }
        return when (val push = MmsParser.parsePushData(file.readBytes())) {
            is ParsedMmsPdu.Retrieved -> DownloadedMms(-1, push.from, push.content, push.attachments)
            is ParsedMmsPdu.Notification -> lookup(sim, owner, push.from, push.transactionId, push.contentLocation, null)
            else -> DownloadedMms(-1, "", "", emptyList())
        }
    }

    private fun lookup(sim: String, owner: String, sender: String, tx: String, location: String, id: Long?): DownloadedMms? {
        val record = PendingMmsRecord(sim, owner, sender, Instant.ofEpochMilli(now).toString(), tx,
            location, ticket.sub, -1, now, matchedMmsId = id)
        val result = MmsInboxReader.findDownloadedMms(context, record, emptySet(), allowSenderFallback = false)
        if (result !is MmsLookupResult.Found || !result.candidate.newDelivery(ticket.sub, now)) return null
        return result.mms
    }
}
