package com.httpsms

import android.content.Context
import android.telephony.SmsMessage
import androidx.work.ExistingWorkPolicy
import androidx.work.OneTimeWorkRequestBuilder
import androidx.work.WorkManager
import androidx.work.Worker
import androidx.work.WorkerParameters
import androidx.work.workDataOf
import java.io.DataInputStream
import java.io.DataOutputStream
import java.io.File
import java.util.concurrent.TimeUnit

internal data class Inbound(
    val mms: Boolean, val sub: Int, val received: Long, val session: String?,
    val format: String, val parts: List<ByteArray>
) {
    @Suppress("DEPRECATION")
    fun smsParts() = parts.map {
        checkNotNull(if (format.isEmpty()) SmsMessage.createFromPdu(it) else SmsMessage.createFromPdu(it, format))
    }
}

/** Only uncommitted deliveries live here. Neither SQLite metadata nor WorkManager contains a PDU. */
internal class InboundSpool(private val folder: File) {
    private fun file(digest: String) = File(folder, "$digest.pdu")

    fun stage(digest: String, item: Inbound): Inbound {
        val target = file(digest)
        read(digest)?.let { return it }
        folder.mkdirs()
        val scratch = File(folder, "$digest.new")
        try {
            scratch.outputStream().use { stream ->
                val output = DataOutputStream(stream.buffered())
                output.writeBoolean(item.mms)
                output.writeInt(item.sub)
                output.writeLong(item.received)
                output.writeUTF(item.session.orEmpty())
                output.writeUTF(item.format)
                output.writeInt(item.parts.size)
                for (part in item.parts) {
                    output.writeInt(part.size)
                    output.write(part)
                }
                output.flush()
                stream.fd.sync()
            }
            check(scratch.renameTo(target))
            return item
        } finally {
            scratch.delete()
        }
    }

    fun pending(): List<String> = folder.listFiles().orEmpty().mapNotNull { file ->
        if (file.extension == "new" && System.currentTimeMillis() - file.lastModified() > TimeUnit.HOURS.toMillis(1)) {
            file.delete()
        }
        file.nameWithoutExtension.takeIf { file.extension == "pdu" }
    }

    fun read(digest: String): Inbound? {
        val file = file(digest)
        if (!file.exists()) return null
        return DataInputStream(file.inputStream().buffered()).use { input ->
            Inbound(input.readBoolean(), input.readInt(), input.readLong(), input.readUTF().ifEmpty { null },
                input.readUTF(), List(input.readInt()) { ByteArray(input.readInt()).also(input::readFully) })
        }
    }

    fun remove(digest: String) {
        val file = file(digest)
        check(file.delete() || !file.exists())
    }
}

/** Replays a private spool entry after an interrupted default-app delivery. */
class InboundWorker(context: Context, params: WorkerParameters) : Worker(context, params) {
    /** Stages new broadcasts and reschedules uncommitted spool entries after restart. */
    companion object {
        private fun spool(context: Context) = InboundSpool(File(context.noBackupFilesDir, "inbound"))

        internal fun stage(context: Context, digest: String, item: Inbound) {
            val original = spool(context).stage(digest, item)
            runCatching { MessageLedger.get(context).reserve(digest, DeliveryReceipt(original.received, true, original.session)) }
            // Already on the receiver's serial executor. Don't wait for a job slot to show a text.
            if (!original.mms && runCatching { deliver(context, digest) }.isSuccess) return
            enqueue(context, digest, ExistingWorkPolicy.APPEND_OR_REPLACE)
        }

        internal fun reconcile(context: Context) {
            if (!context.localAccess()) return
            for (digest in spool(context).pending()) enqueue(context, digest, ExistingWorkPolicy.KEEP)
            IncomingMms.reconcile(context)
        }

        private fun enqueue(context: Context, digest: String, policy: ExistingWorkPolicy) {
            val work = OneTimeWorkRequestBuilder<InboundWorker>()
                .setInputData(workDataOf("digest" to digest)).build()
            WorkManager.getInstance(context).enqueueUniqueWork("inbound.$digest", policy, work).result.get()
        }

        // A recovery worker may have found the spool file during the broadcast.
        @Synchronized
        private fun deliver(context: Context, digest: String) {
            val queue = spool(context)
            val item = queue.read(digest) ?: return
            check(context.localAccess())
            val ticket = item.session?.let { ForwardTicket(it, item.sub, false) }
            val pdu = if (item.mms) checkNotNull(MmsParser.decode(item.parts.single())) else null
            val delivery = Delivery(digest, false, ticket, item.received)
            routeDelivery(delivery, MessageLedger.get(context), {}, { received ->
                if (pdu != null) MmsStorage.pending(context, item.sub, received, pdu, digest)
                else {
                    val sms = item.smsParts()
                    val text = IncomingText(sms.first().displayOriginatingAddress.orEmpty().ifBlank { "Unknown" },
                        sms.joinToString("") { it.messageBody.orEmpty() }, sms.first().timestampMillis)
                    MessageStore.insertSms(context, item.sub, text, received)
                }
            }) { id, received, session ->
                if (pdu != null) {
                    val original = item.copy(received = received, session = session)
                    IncomingMms.receive(context, digest, id, original, pdu)
                } else LocalDelivery.delivered(context, false, id, received, session)
            }
            if (item.mms) IncomingMms.reconcile(context)
            queue.remove(digest)
        }
    }

    override fun doWork(): Result {
        val digest = inputData.getString("digest") ?: return Result.failure()
        return try {
            deliver(applicationContext, digest)
            Result.success()
        } catch (_: Exception) {
            Result.retry()
        }
    }
}
