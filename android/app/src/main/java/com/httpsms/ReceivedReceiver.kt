package com.httpsms

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.provider.Telephony
import android.util.Base64
import androidx.work.BackoffPolicy
import androidx.work.Constraints
import androidx.work.Data
import androidx.work.ExistingWorkPolicy
import androidx.work.NetworkType
import androidx.work.OneTimeWorkRequest
import androidx.work.WorkManager
import androidx.work.Worker
import androidx.work.WorkerParameters
import androidx.work.workDataOf
import timber.log.Timber
import java.io.File
import java.io.FileOutputStream
import java.time.ZoneOffset
import java.time.ZonedDateTime
import java.time.format.DateTimeFormatter
import java.util.concurrent.TimeUnit

class ReceivedReceiver: BroadcastReceiver()
{
    companion object {
        private const val MMS_POLL_ITERATIONS = 15
        private const val MMS_POLL_INTERVAL_MS = 2000L
        private const val MAX_MMS_POLL_RETRIES = 6
    }

    override fun onReceive(context: Context, intent: Intent) {
        if (intent.action == Telephony.Sms.Intents.SMS_RECEIVED_ACTION) {
            handleSmsReceived(context, intent)
        } else if (intent.action == Telephony.Sms.Intents.WAP_PUSH_RECEIVED_ACTION) {
            handleMmsReceived(context, intent)
        } else {
            Timber.e("received invalid intent with action [${intent.action}]")
        }
    }

    private fun handleSmsReceived(context: Context, intent: Intent) {
        var smsSender = ""
        var smsBody = ""

        for (smsMessage in Telephony.Sms.Intents.getMessagesFromIntent(intent)) {
            smsSender = smsMessage.displayOriginatingAddress
            smsBody += smsMessage.messageBody
        }

        val (sim, owner) = getSimAndOwner(context, intent)

        if (!Settings.isIncomingMessageEnabled(context, sim)) {
            Timber.w("[${sim}] is not active for incoming messages")
            return
        }

        handleMessageReceived(
            context,
            sim,
            smsSender,
            owner,
            smsBody
        )
    }

    private fun handleMmsReceived(context: Context, intent: Intent) {
        val pushData = intent.getByteArrayExtra("data") ?: return
        val (sim, owner) = getSimAndOwner(context, intent)

        if (!Settings.isIncomingMessageEnabled(context, sim)) {
            Timber.w("[${sim}] is not active for incoming messages")
            return
        }

        if (!Settings.isLoggedIn(context)) {
            Timber.w("[${sim}] user is not logged in")
            return
        }

        if (!Settings.getActiveStatus(context, sim)) {
            Timber.w("[${sim}] user is not active")
            return
        }

        when (val parsed = MmsParser.parsePushData(pushData)) {
            is ParsedMmsPdu.Retrieved -> {
                if (parsed.from.isBlank()) {
                    Timber.w("[${sim}] received RetrieveConf MMS with empty sender address, ignoring")
                    return
                }
                if (parsed.content.isEmpty() && parsed.attachments.isEmpty()) {
                    Timber.w("[${sim}] received RetrieveConf MMS with no text or supported attachments, ignoring")
                    return
                }
                val attachmentFiles = parsed.attachments.mapIndexed { index, attachment ->
                    val tempFile = File(context.cacheDir, "received_mms_${System.currentTimeMillis()}_$index")
                    FileOutputStream(tempFile).use { it.write(attachment.data) }
                    "${tempFile.absolutePath}|${attachment.contentType}|${attachment.name}"
                }
                handleMessageReceived(
                    context,
                    sim,
                    parsed.from,
                    owner,
                    parsed.content,
                    attachmentFiles.toTypedArray()
                )
            }

            is ParsedMmsPdu.Notification -> {
                enqueuePendingMmsWorker(context, sim, owner, parsed)
            }

            is ParsedMmsPdu.Unsupported -> {
                Timber.d("Received MMS PDU of type [${parsed.pduTypeName}], ignoring.")
            }

            null -> {
                Timber.w("Could not parse incoming MMS WAP push PDU, ignoring.")
            }
        }
    }

    private fun enqueuePendingMmsWorker(
        context: Context,
        sim: String,
        owner: String,
        notification: ParsedMmsPdu.Notification
    ) {
        val receivedAtMillis = System.currentTimeMillis()
        val timestamp = DateTimeFormatter.ofPattern(Constants.TIMESTAMP_PATTERN)
            .format(ZonedDateTime.now(ZoneOffset.UTC))
            .replace("+", "Z")
        val maxExistingMmsId = MmsInboxReader.getLatestInboxMmsId(context)

        val constraints = Constraints.Builder()
            .setRequiredNetworkType(NetworkType.CONNECTED)
            .build()

        val inputData: Data = workDataOf(
            Constants.KEY_MESSAGE_SIM to sim,
            Constants.KEY_MESSAGE_TO to owner,
            Constants.KEY_MESSAGE_FROM to notification.from,
            Constants.KEY_MESSAGE_TIMESTAMP to timestamp,
            Constants.KEY_MMS_TRANSACTION_ID to notification.transactionId,
            Constants.KEY_MMS_CONTENT_LOCATION to notification.contentLocation,
            Constants.KEY_MMS_MAX_EXISTING_ID to maxExistingMmsId,
            Constants.KEY_MMS_RECEIVED_AT_MS to receivedAtMillis
        )

        val work = OneTimeWorkRequest
            .Builder(PendingMmsWorker::class.java)
            .setConstraints(constraints)
            .setBackoffCriteria(BackoffPolicy.LINEAR, 15, TimeUnit.SECONDS)
            .setInputData(inputData)
            .build()

        val uniqueName = MmsParser.buildUniqueWorkName(
            notification.transactionId,
            notification.contentLocation,
            receivedAtMillis
        )

        WorkManager
            .getInstance(context)
            .enqueueUniqueWork(uniqueName, ExistingWorkPolicy.KEEP, work)

        Timber.d("pending MMS work enqueued with ID [${work.id}] name [$uniqueName] from [${notification.from}] to [$owner]")
    }

    private fun getSimAndOwner(context: Context, intent: Intent): Pair<String, String> {
        var sim = Constants.SIM1
        var owner = Settings.getSIM1PhoneNumber(context)
        if (intent.getIntExtra("android.telephony.extra.SLOT_INDEX", 0) > 0 && Settings.isDualSIM(context)) {
            owner = Settings.getSIM2PhoneNumber(context)
            sim = Constants.SIM2
        }
        return Pair(sim, owner)
    }

    private fun handleMessageReceived(context: Context, sim: String, from: String, to : String, content: String, attachments: Array<String>? = null) {
        val timestamp = ZonedDateTime.now(ZoneOffset.UTC)

        if (!Settings.isLoggedIn(context)) {
            Timber.w("[${sim}] user is not logged in")
            return
        }

        if (!Settings.getActiveStatus(context, sim)) {
            Timber.w("[${sim}] user is not active")
            return
        }

        var body = content;
        if (Settings.encryptReceivedMessages(context)) {
            body = Encrypter.encrypt(Settings.getEncryptionKey(context)!!, content)
        }

        val constraints = Constraints.Builder()
            .setRequiredNetworkType(NetworkType.CONNECTED)
            .build()

        val inputData: Data = workDataOf(
            Constants.KEY_MESSAGE_FROM to from,
            Constants.KEY_MESSAGE_TO to to,
            Constants.KEY_MESSAGE_SIM to sim,
            Constants.KEY_MESSAGE_CONTENT to body,
            Constants.KEY_MESSAGE_ENCRYPTED to Settings.encryptReceivedMessages(context),
            Constants.KEY_MESSAGE_TIMESTAMP to DateTimeFormatter.ofPattern(Constants.TIMESTAMP_PATTERN).format(timestamp).replace("+", "Z"),
            Constants.KEY_MESSAGE_ATTACHMENTS to attachments
        )

        val work = OneTimeWorkRequest
            .Builder(ReceivedSmsWorker::class.java)
            .setConstraints(constraints)
            .setInputData(inputData)
            .build()

        WorkManager
            .getInstance(context)
            .enqueue(work)

        Timber.d("work enqueued with ID [${work.id}] for received message from [${from}] to [${to}]")
    }

    internal class PendingMmsWorker(appContext: Context, workerParams: WorkerParameters) : Worker(appContext, workerParams) {
        override fun doWork(): Result {
            val sim = inputData.getString(Constants.KEY_MESSAGE_SIM) ?: return Result.failure()
            val to = inputData.getString(Constants.KEY_MESSAGE_TO) ?: return Result.failure()
            val expectedFrom = inputData.getString(Constants.KEY_MESSAGE_FROM) ?: ""
            val timestamp = inputData.getString(Constants.KEY_MESSAGE_TIMESTAMP) ?: Settings.currentTimestamp()
            val transactionId = inputData.getString(Constants.KEY_MMS_TRANSACTION_ID) ?: ""
            val contentLocation = inputData.getString(Constants.KEY_MMS_CONTENT_LOCATION) ?: ""
            val maxExistingMmsId = inputData.getLong(Constants.KEY_MMS_MAX_EXISTING_ID, -1L)
            val receivedAtMillis = inputData.getLong(Constants.KEY_MMS_RECEIVED_AT_MS, System.currentTimeMillis())

            if (!Settings.isLoggedIn(applicationContext)) {
                Timber.w("[$sim] user is not logged in, aborting pending MMS upload")
                return Result.failure()
            }

            if (!Settings.getActiveStatus(applicationContext, sim) || !Settings.isIncomingMessageEnabled(applicationContext, sim)) {
                Timber.w("[$sim] incoming messages are not active, aborting pending MMS upload")
                return Result.failure()
            }

            if (!MmsInboxReader.hasReadSmsPermission(applicationContext)) {
                Timber.e("[$sim] READ_SMS permission missing; cannot read downloaded MMS from system provider")
                return Result.failure()
            }

            var downloadedMms: DownloadedMms? = null
            for (attempt in 0 until MMS_POLL_ITERATIONS) {
                if (isStopped) {
                    return Result.retry()
                }
                val unavailableIds = MmsInboxReader.getUnavailableMmsIds(applicationContext)
                val candidate = MmsInboxReader.findDownloadedMms(
                    context = applicationContext,
                    transactionId = transactionId,
                    contentLocation = contentLocation,
                    expectedFrom = expectedFrom,
                    maxExistingMmsId = maxExistingMmsId,
                    receivedAtMillis = receivedAtMillis,
                    processedIds = unavailableIds
                )
                if (candidate != null && MmsInboxReader.tryClaimMmsId(applicationContext, candidate.id)) {
                    downloadedMms = candidate
                    break
                }
                if (attempt < MMS_POLL_ITERATIONS - 1) {
                    try {
                        Thread.sleep(MMS_POLL_INTERVAL_MS)
                    } catch (_: InterruptedException) {
                        Thread.currentThread().interrupt()
                        return Result.retry()
                    }
                }
            }

            if (downloadedMms == null) {
                if (runAttemptCount < MAX_MMS_POLL_RETRIES) {
                    Timber.d("[$sim] downloaded MMS not in provider yet (runAttempt=$runAttemptCount), retrying")
                    return Result.retry()
                }
                Timber.w("[$sim] timed out waiting for downloaded MMS (tr_id=[$transactionId]) in system provider")
                return Result.failure()
            }

            var uploaded = false
            return try {
                if (downloadedMms.from.isBlank()) {
                    Timber.w("[$sim] downloaded MMS [${downloadedMms.id}] has empty sender address, aborting")
                    return Result.failure()
                }

                val encrypted = Settings.encryptReceivedMessages(applicationContext)
                val body = if (encrypted) {
                    Encrypter.encrypt(Settings.getEncryptionKey(applicationContext)!!, downloadedMms.content)
                } else {
                    downloadedMms.content
                }

                val attachments = downloadedMms.attachments.map { attachment ->
                    ReceivedAttachment(
                        name = attachment.name,
                        contentType = attachment.contentType,
                        content = Base64.encodeToString(attachment.data, Base64.NO_WRAP)
                    )
                }

                Timber.i("[$sim] forwarding downloaded MMS [${downloadedMms.id}] from [${downloadedMms.from}] to [$to] with [${attachments.size}] attachment(s)")

                val request = ReceivedMessageRequest(
                    sim = sim,
                    from = downloadedMms.from,
                    to = to,
                    content = body,
                    encrypted = encrypted,
                    timestamp = timestamp,
                    attachments = attachments.ifEmpty { null }
                )

                uploaded = HttpSmsApiService.create(applicationContext).receive(request)
                if (uploaded) Result.success() else Result.retry()
            } finally {
                MmsInboxReader.releaseMmsId(applicationContext, downloadedMms.id, markProcessed = uploaded)
            }
        }
    }

    internal class ReceivedSmsWorker(appContext: Context, workerParams: WorkerParameters) : Worker(appContext, workerParams) {
        override fun doWork(): Result {
            Timber.i("[${this.inputData.getString(Constants.KEY_MESSAGE_SIM)}] forwarding received message from [${this.inputData.getString(Constants.KEY_MESSAGE_FROM)}] to [${this.inputData.getString(Constants.KEY_MESSAGE_TO)}]")

            val sim = this.inputData.getString(Constants.KEY_MESSAGE_SIM)!!
            val from = this.inputData.getString(Constants.KEY_MESSAGE_FROM)!!
            val to = this.inputData.getString(Constants.KEY_MESSAGE_TO)!!
            val content = this.inputData.getString(Constants.KEY_MESSAGE_CONTENT)!!
            val encrypted = this.inputData.getBoolean(Constants.KEY_MESSAGE_ENCRYPTED, false)
            val timestamp = this.inputData.getString(Constants.KEY_MESSAGE_TIMESTAMP)!!

            val attachmentsData = inputData.getStringArray(Constants.KEY_MESSAGE_ATTACHMENTS)
            val attachments = attachmentsData?.mapNotNull {
                val parts = it.split("|", limit = 3)
                if (parts.size < 3) {
                    return@mapNotNull null
                }
                val file = File(parts[0])
                if (file.exists()) {
                    val bytes = file.readBytes()
                    val base64Content = Base64.encodeToString(bytes, Base64.NO_WRAP)
                    ReceivedAttachment(
                        name = parts[2],
                        contentType = parts[1],
                        content = base64Content
                    )
                } else {
                    null
                }
            }

            val request = ReceivedMessageRequest(
                sim = sim,
                from = from,
                to = to,
                content = content,
                encrypted = encrypted,
                timestamp = timestamp,
                attachments = attachments?.ifEmpty { null }
            )

            val success = HttpSmsApiService.create(applicationContext).receive(request)

            if (success) {
                // Only clean up temp files after a successful upload so retries retain attachments.
                attachmentsData?.forEach {
                    val path = it.split("|", limit = 3)[0]
                    val file = File(path)
                    if (file.exists()) {
                        file.delete()
                    }
                }
                return Result.success()
            }

            return Result.retry()
        }
    }
}
