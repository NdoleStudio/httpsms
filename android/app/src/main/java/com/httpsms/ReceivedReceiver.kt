package com.httpsms

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.provider.Telephony
import android.telephony.SubscriptionManager
import android.util.Base64
import androidx.work.BackoffPolicy
import androidx.work.Constraints
import androidx.work.CoroutineWorker
import androidx.work.Data
import androidx.work.ExistingWorkPolicy
import androidx.work.NetworkType
import androidx.work.OneTimeWorkRequest
import androidx.work.WorkManager
import androidx.work.Worker
import androidx.work.WorkerParameters
import androidx.work.workDataOf
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.delay
import kotlinx.coroutines.withContext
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
        private const val MMS_PROVIDER_OBSERVER_WORK_NAME = "mms_provider_sync_observer"
        private const val MMS_PROVIDER_IMMEDIATE_WORK_NAME = "mms_provider_sync_immediate"

        fun cancelPendingMmsWork(context: Context) {
            val wm = WorkManager.getInstance(context)
            wm.cancelAllWorkByTag(Constants.TAG_PENDING_MMS_WORK)
            wm.cancelUniqueWork(MMS_PROVIDER_OBSERVER_WORK_NAME)
            wm.cancelUniqueWork(MMS_PROVIDER_IMMEDIATE_WORK_NAME)
        }

        fun schedulePendingMmsSyncIfNeeded(
            context: Context,
            checkImmediately: Boolean = false,
            immediateDelaySeconds: Long = 0L,
            armObserverPolicy: ExistingWorkPolicy = ExistingWorkPolicy.KEEP
        ) {
            val pending = Settings.getPendingMmsRecords(context)
            if (pending.isEmpty()) {
                return
            }

            if (checkImmediately) {
                val immediateConstraints = Constraints.Builder()
                    .setRequiredNetworkType(NetworkType.CONNECTED)
                    .build()
                val immediateBuilder = OneTimeWorkRequest
                    .Builder(MmsProviderSyncWorker::class.java)
                    .setConstraints(immediateConstraints)
                    .setInputData(workDataOf(Constants.KEY_MMS_SYNC_IS_OBSERVER to false))
                    .addTag(Constants.TAG_PENDING_MMS_WORK)
                if (immediateDelaySeconds > 0L) {
                    immediateBuilder.setInitialDelay(immediateDelaySeconds, TimeUnit.SECONDS)
                }
                WorkManager.getInstance(context).enqueueUniqueWork(
                    MMS_PROVIDER_IMMEDIATE_WORK_NAME,
                    ExistingWorkPolicy.KEEP,
                    immediateBuilder.build()
                )
            }

            val observerConstraints = Constraints.Builder()
                .setRequiredNetworkType(NetworkType.CONNECTED)
                .addContentUriTrigger(Telephony.Mms.CONTENT_URI, true)
                .addContentUriTrigger(Telephony.MmsSms.CONTENT_URI, true)
                .setTriggerContentUpdateDelay(5, TimeUnit.SECONDS)
                .setTriggerContentMaxDelay(30, TimeUnit.SECONDS)
                .build()

            val observerWork = OneTimeWorkRequest
                .Builder(MmsProviderSyncWorker::class.java)
                .setConstraints(observerConstraints)
                .setInputData(workDataOf(Constants.KEY_MMS_SYNC_IS_OBSERVER to true))
                .addTag(Constants.TAG_PENDING_MMS_WORK)
                .build()

            WorkManager.getInstance(context).enqueueUniqueWork(
                MMS_PROVIDER_OBSERVER_WORK_NAME,
                armObserverPolicy,
                observerWork
            )
            Timber.d("Scheduled MMS provider sync observer for [${pending.size}] pending MMS record(s)")
        }

        internal fun matchesCurrentAccount(context: Context, recordFingerprint: String): Boolean {
            val currentFingerprint = Settings.getAccountFingerprint(context)
            return currentFingerprint.isNotBlank() && recordFingerprint == currentFingerprint
        }

        internal fun uploadDownloadedMms(
            context: Context,
            record: PendingMmsRecord,
            downloadedMms: DownloadedMms
        ): ReceiveResult {
            val encryptionKey = Settings.getEncryptionKey(context)
            val encrypted = Settings.encryptReceivedMessages(context) && !encryptionKey.isNullOrEmpty()
            val body = MmsParser.prepareContentForUpload(downloadedMms.content, encrypted, encryptionKey)

            val attachments = downloadedMms.attachments.map { attachment ->
                ReceivedAttachment(
                    name = attachment.name,
                    contentType = attachment.contentType,
                    content = Base64.encodeToString(attachment.data, Base64.NO_WRAP)
                )
            }

            Timber.i("[${record.sim}] forwarding downloaded MMS [${downloadedMms.id}] from [${downloadedMms.from}] to [${record.to}] with [${attachments.size}] attachment(s)")

            val request = ReceivedMessageRequest(
                sim = record.sim,
                from = downloadedMms.from,
                to = record.to,
                content = body,
                encrypted = encrypted,
                timestamp = record.timestamp,
                attachments = attachments.ifEmpty { null }
            )

            return HttpSmsApiService.create(context).receiveWithResult(request)
        }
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
            val subscriptionId = getSubscriptionId(intent)
            val latest = MmsInboxReader.getLatestInboxMmsId(context, subscriptionId)
            Settings.advanceMmsSimBaselineId(context, sim, latest)
            if (subscriptionId >= 0) {
                Settings.advanceMmsInboxBaselineId(context, subscriptionId, latest)
            }
            return
        }

        if (!Settings.isLoggedIn(context)) {
            Timber.w("[${sim}] user is not logged in")
            return
        }

        if (!Settings.getActiveStatus(context, sim)) {
            Timber.w("[${sim}] user is not active")
            val subscriptionId = getSubscriptionId(intent)
            val latest = MmsInboxReader.getLatestInboxMmsId(context, subscriptionId)
            Settings.advanceMmsSimBaselineId(context, sim, latest)
            if (subscriptionId >= 0) {
                Settings.advanceMmsInboxBaselineId(context, subscriptionId, latest)
            }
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
                val subscriptionId = getSubscriptionId(intent)
                enqueuePendingMmsWorker(context, sim, owner, subscriptionId, parsed)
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
        subscriptionId: Int,
        notification: ParsedMmsPdu.Notification
    ) {
        val receivedAtMillis = System.currentTimeMillis()
        val accountFingerprint = Settings.getAccountFingerprint(context)
        val incomingKey = MmsParser.buildUniqueWorkName(
            sim = sim,
            subscriptionId = subscriptionId,
            transactionId = notification.transactionId,
            contentLocation = notification.contentLocation,
            receivedAtMillis = receivedAtMillis
        )

        if (Settings.isNotificationKeyProcessed(context, incomingKey, receivedAtMillis)) {
            Timber.d("[$sim] duplicate MMS notification [$incomingKey] already completed; ignoring")
            return
        }

        // Reuse any existing active record for the same notification key/account so repeat pushes
        // preserve the original inbox snapshot and timestamp without querying a newer snapshot.
        val existing = Settings.getPendingMmsRecord(context, incomingKey, receivedAtMillis)
            ?.takeIf { it.accountFingerprint == accountFingerprint }
        val record = existing ?: run {
            val timestamp = DateTimeFormatter.ofPattern(Constants.TIMESTAMP_PATTERN)
                .format(ZonedDateTime.now(ZoneOffset.UTC))
                .replace("+", "Z")
            val maxExistingMmsId = MmsInboxReader.getPreNotificationInboxMmsId(context, sim, subscriptionId, receivedAtMillis)
            val incomingRecord = PendingMmsRecord(
                sim = sim,
                to = owner,
                from = notification.from,
                timestamp = timestamp,
                transactionId = notification.transactionId,
                contentLocation = notification.contentLocation,
                subscriptionId = subscriptionId,
                maxExistingMmsId = maxExistingMmsId,
                receivedAtMillis = receivedAtMillis,
                accountFingerprint = accountFingerprint
            )
            Settings.addPendingMmsRecord(context, incomingRecord, receivedAtMillis)
        }

        val constraints = Constraints.Builder()
            .setRequiredNetworkType(NetworkType.CONNECTED)
            .build()

        val inputData: Data = workDataOf(
            Constants.KEY_MESSAGE_SIM to record.sim,
            Constants.KEY_MESSAGE_TO to record.to,
            Constants.KEY_MESSAGE_FROM to record.from,
            Constants.KEY_MESSAGE_TIMESTAMP to record.timestamp,
            Constants.KEY_MMS_TRANSACTION_ID to record.transactionId,
            Constants.KEY_MMS_CONTENT_LOCATION to record.contentLocation,
            Constants.KEY_MMS_SUBSCRIPTION_ID to record.subscriptionId,
            Constants.KEY_MMS_MAX_EXISTING_ID to record.maxExistingMmsId,
            Constants.KEY_MMS_RECEIVED_AT_MS to record.receivedAtMillis,
            Constants.KEY_MMS_ACCOUNT_FINGERPRINT to record.accountFingerprint
        )

        val work = OneTimeWorkRequest
            .Builder(PendingMmsWorker::class.java)
            .setConstraints(constraints)
            .setBackoffCriteria(BackoffPolicy.LINEAR, 15, TimeUnit.SECONDS)
            .setInputData(inputData)
            .addTag(Constants.TAG_PENDING_MMS_WORK)
            .build()

        val uniqueName = record.uniqueKey()

        WorkManager
            .getInstance(context)
            .enqueueUniqueWork(uniqueName, ExistingWorkPolicy.KEEP, work)

        Timber.d("pending MMS work enqueued with ID [${work.id}] name [$uniqueName] subId [$subscriptionId] from [${notification.from}] to [$owner]")
    }

    private fun getSubscriptionId(intent: Intent): Int {
        val subIndex = intent.getIntExtra(
            SubscriptionManager.EXTRA_SUBSCRIPTION_INDEX,
            SubscriptionManager.INVALID_SUBSCRIPTION_ID
        )
        if (subIndex != SubscriptionManager.INVALID_SUBSCRIPTION_ID) {
            return subIndex
        }
        return intent.getIntExtra("subscription", SubscriptionManager.INVALID_SUBSCRIPTION_ID)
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

        val encryptionKey = Settings.getEncryptionKey(context)
        val encrypted = Settings.encryptReceivedMessages(context) && !encryptionKey.isNullOrEmpty()
        val body = MmsParser.prepareContentForUpload(content, encrypted, encryptionKey)

        val constraints = Constraints.Builder()
            .setRequiredNetworkType(NetworkType.CONNECTED)
            .build()

        val inputData: Data = workDataOf(
            Constants.KEY_MESSAGE_FROM to from,
            Constants.KEY_MESSAGE_TO to to,
            Constants.KEY_MESSAGE_SIM to sim,
            Constants.KEY_MESSAGE_CONTENT to body,
            Constants.KEY_MESSAGE_ENCRYPTED to encrypted,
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

    internal class PendingMmsWorker(appContext: Context, workerParams: WorkerParameters) : CoroutineWorker(appContext, workerParams) {
        override suspend fun doWork(): Result {
            val sim = inputData.getString(Constants.KEY_MESSAGE_SIM) ?: return Result.failure()
            val to = inputData.getString(Constants.KEY_MESSAGE_TO) ?: return Result.failure()
            val expectedFrom = inputData.getString(Constants.KEY_MESSAGE_FROM) ?: ""
            val timestamp = inputData.getString(Constants.KEY_MESSAGE_TIMESTAMP) ?: Settings.currentTimestamp()
            val transactionId = inputData.getString(Constants.KEY_MMS_TRANSACTION_ID) ?: ""
            val contentLocation = inputData.getString(Constants.KEY_MMS_CONTENT_LOCATION) ?: ""
            val subscriptionId = inputData.getInt(Constants.KEY_MMS_SUBSCRIPTION_ID, SubscriptionManager.INVALID_SUBSCRIPTION_ID)
            val maxExistingMmsId = inputData.getLong(Constants.KEY_MMS_MAX_EXISTING_ID, -1L)
            val receivedAtMillis = inputData.getLong(Constants.KEY_MMS_RECEIVED_AT_MS, System.currentTimeMillis())
            val accountFingerprint = inputData.getString(Constants.KEY_MMS_ACCOUNT_FINGERPRINT) ?: ""

            val initialRecord = PendingMmsRecord(
                sim = sim,
                to = to,
                from = expectedFrom,
                timestamp = timestamp,
                transactionId = transactionId,
                contentLocation = contentLocation,
                subscriptionId = subscriptionId,
                maxExistingMmsId = maxExistingMmsId,
                receivedAtMillis = receivedAtMillis,
                accountFingerprint = accountFingerprint
            )

            if (!Settings.isLoggedIn(applicationContext) || !matchesCurrentAccount(applicationContext, accountFingerprint)) {
                Timber.w("[$sim] account changed or logged out, dropping pending MMS record")
                Settings.removePendingMmsRecord(applicationContext, initialRecord.uniqueKey())
                return Result.failure()
            }

            if (!Settings.getActiveStatus(applicationContext, sim) || !Settings.isIncomingMessageEnabled(applicationContext, sim)) {
                Timber.w("[$sim] incoming messages are not active, aborting pending MMS upload")
                Settings.removePendingMmsRecord(applicationContext, initialRecord.uniqueKey())
                return Result.failure()
            }

            if (!MmsInboxReader.hasReadSmsPermission(applicationContext)) {
                Timber.e("[$sim] READ_SMS permission missing; cannot read downloaded MMS from system provider")
                return Result.failure()
            }

            val recordKey = initialRecord.uniqueKey()
            if (!MmsInboxReader.tryClaimPendingKey(recordKey)) {
                Timber.d("[$sim] pending MMS key [$recordKey] is already being processed by another worker, deferring")
                return Result.retry()
            }

            return try {
                // Always reload the persisted record so retries see any bound matchedMmsId and original snapshot.
                val record = withContext(Dispatchers.IO) {
                    Settings.getPendingMmsRecord(applicationContext, recordKey)
                }
                if (record == null) {
                    Timber.d("[$sim] pending MMS key [$recordKey] was already completed by another worker")
                    return Result.success()
                }
                if (!matchesCurrentAccount(applicationContext, record.accountFingerprint)) {
                    Timber.w("[$sim] account changed for pending MMS key [$recordKey], dropping record")
                    Settings.removePendingMmsRecord(applicationContext, recordKey)
                    return Result.failure()
                }

                var downloadedMms: DownloadedMms? = null
                var encounteredReadError = false
                for (attempt in 0 until MMS_POLL_ITERATIONS) {
                    if (isStopped) {
                        return Result.retry()
                    }
                    val lookup = withContext(Dispatchers.IO) {
                        val processedIds = Settings.getProcessedMmsIds(applicationContext)
                        val inFlightIds = MmsInboxReader.getInFlightMmsIds()
                        val otherPending = Settings.getPendingMmsRecords(applicationContext)
                            .filter { it.uniqueKey() != recordKey }
                        MmsInboxReader.findDownloadedMms(
                            context = applicationContext,
                            record = record,
                            processedIds = processedIds,
                            inFlightIds = inFlightIds,
                            otherPendingRecords = otherPending,
                            // Give exact tr_id/ct_l matches first shot before allowing sender-only fallback.
                            allowSenderFallback = attempt > 0 || runAttemptCount > 0
                        )
                    }
                    when (lookup) {
                        is MmsLookupResult.Found -> {
                            val claimed = withContext(Dispatchers.IO) {
                                MmsInboxReader.tryClaimAndBindMms(applicationContext, recordKey, lookup.candidate, lookup.usedSenderFallback)
                            }
                            if (claimed) {
                                downloadedMms = lookup.mms
                                break
                            }
                        }

                        is MmsLookupResult.AlreadyProcessed -> {
                            Timber.d("[$sim] exact MMS match (tr_id=[${record.transactionId}]) was already processed; retiring pending record")
                            withContext(Dispatchers.IO) {
                                Settings.markNotificationKeyProcessed(applicationContext, recordKey)
                                Settings.removePendingMmsRecord(applicationContext, recordKey)
                            }
                            return Result.success()
                        }

                        is MmsLookupResult.ReadError -> {
                            encounteredReadError = true
                        }

                        is MmsLookupResult.NotReady -> {
                            // Keep polling until the default Messages app writes the downloaded MMS.
                        }
                    }
                    if (attempt < MMS_POLL_ITERATIONS - 1) {
                        // Suspend without occupying a WorkManager worker thread between polls.
                        delay(MMS_POLL_INTERVAL_MS)
                    }
                }

                if (downloadedMms == null) {
                    if (runAttemptCount < MAX_MMS_POLL_RETRIES) {
                        Timber.d("[$sim] downloaded MMS not ready yet (runAttempt=$runAttemptCount, readError=$encounteredReadError), retrying")
                        return Result.retry()
                    }
                    Timber.i("[$sim] fast poll window elapsed for MMS (tr_id=[${record.transactionId}]); keeping durable pending record and arming MMS provider observer")
                    schedulePendingMmsSyncIfNeeded(
                        context = applicationContext,
                        checkImmediately = encounteredReadError,
                        immediateDelaySeconds = 15L
                    )
                    return Result.success()
                }

                var markProcessed = false
                try {
                    if (!matchesCurrentAccount(applicationContext, record.accountFingerprint)) {
                        Timber.w("[$sim] account changed before upload, dropping pending MMS [${downloadedMms.id}]")
                        Settings.removePendingMmsRecord(applicationContext, recordKey)
                        return Result.failure()
                    }

                    if (downloadedMms.from.isBlank()) {
                        Timber.w("[$sim] downloaded MMS [${downloadedMms.id}] has empty sender address, aborting")
                        Settings.removePendingMmsRecord(applicationContext, recordKey)
                        return Result.failure()
                    }

                    val uploadResult = withContext(Dispatchers.IO) {
                        uploadDownloadedMms(applicationContext, record, downloadedMms)
                    }
                    when (uploadResult) {
                        ReceiveResult.SUCCESS -> {
                            markProcessed = true
                            Settings.markNotificationKeyProcessed(applicationContext, recordKey)
                            Settings.removePendingMmsRecord(applicationContext, recordKey)
                            Result.success()
                        }

                        ReceiveResult.CLIENT_ERROR -> {
                            Timber.e("[$sim] API rejected MMS [${downloadedMms.id}] with 4xx client error; not marking MMS ID as processed")
                            Settings.removePendingMmsRecord(applicationContext, recordKey)
                            Result.failure()
                        }

                        ReceiveResult.RETRYABLE_ERROR -> Result.retry()
                    }
                } finally {
                    MmsInboxReader.releaseMmsId(applicationContext, downloadedMms.id, markProcessed = markProcessed)
                }
            } finally {
                MmsInboxReader.releasePendingKey(recordKey)
            }
        }
    }

    internal class MmsProviderSyncWorker(appContext: Context, workerParams: WorkerParameters) : Worker(appContext, workerParams) {
        override fun doWork(): Result {
            val isObserverRun = inputData.getBoolean(Constants.KEY_MMS_SYNC_IS_OBSERVER, false)

            if (!Settings.isLoggedIn(applicationContext) || !MmsInboxReader.hasReadSmsPermission(applicationContext)) {
                return Result.success()
            }

            if (Settings.getPendingMmsRecords(applicationContext).isEmpty()) {
                return Result.success()
            }

            var hasRetryableFailure = false
            // Pass 1: resolve all exact tr_id/ct_l/bound matches across every pending record first,
            // then Pass 2: allow sender-only fallback for any remaining unresolved records.
            for (allowSenderFallback in listOf(false, true)) {
                val pendingRecords = Settings.getPendingMmsRecords(applicationContext)
                for (snapshotRecord in pendingRecords) {
                    if (isStopped) {
                        break
                    }
                    val recordKey = snapshotRecord.uniqueKey()
                    if (!MmsInboxReader.tryClaimPendingKey(recordKey)) {
                        continue
                    }
                    try {
                        val record = Settings.getPendingMmsRecord(applicationContext, recordKey) ?: continue
                        if (!matchesCurrentAccount(applicationContext, record.accountFingerprint)) {
                            Timber.w("[${record.sim}] pending MMS belongs to a different account, dropping record")
                            Settings.removePendingMmsRecord(applicationContext, recordKey)
                            continue
                        }
                        if (!Settings.getActiveStatus(applicationContext, record.sim) || !Settings.isIncomingMessageEnabled(applicationContext, record.sim)) {
                            Settings.removePendingMmsRecord(applicationContext, recordKey)
                            continue
                        }

                        val processedIds = Settings.getProcessedMmsIds(applicationContext)
                        val inFlightIds = MmsInboxReader.getInFlightMmsIds()
                        val otherPending = Settings.getPendingMmsRecords(applicationContext)
                            .filter { it.uniqueKey() != recordKey }
                        val lookup = MmsInboxReader.findDownloadedMms(
                            context = applicationContext,
                            record = record,
                            processedIds = processedIds,
                            inFlightIds = inFlightIds,
                            otherPendingRecords = otherPending,
                            allowSenderFallback = allowSenderFallback
                        )

                        when (lookup) {
                            is MmsLookupResult.Found -> {
                                val mms = lookup.mms
                                if (!MmsInboxReader.tryClaimAndBindMms(applicationContext, recordKey, lookup.candidate, lookup.usedSenderFallback)) {
                                    continue
                                }
                                var markProcessed = false
                                try {
                                    if (!matchesCurrentAccount(applicationContext, record.accountFingerprint)) {
                                        Timber.w("[${record.sim}] account changed before deferred upload, dropping record")
                                        Settings.removePendingMmsRecord(applicationContext, recordKey)
                                    } else if (mms.from.isBlank()) {
                                        Timber.w("[${record.sim}] deferred MMS [${mms.id}] has empty sender address, dropping pending record")
                                        Settings.removePendingMmsRecord(applicationContext, recordKey)
                                    } else {
                                        when (uploadDownloadedMms(applicationContext, record, mms)) {
                                            ReceiveResult.SUCCESS -> {
                                                markProcessed = true
                                                Settings.markNotificationKeyProcessed(applicationContext, recordKey)
                                                Settings.removePendingMmsRecord(applicationContext, recordKey)
                                            }

                                            ReceiveResult.CLIENT_ERROR -> {
                                                Timber.e("[${record.sim}] API rejected deferred MMS [${mms.id}] with 4xx client error; not marking MMS ID as processed")
                                                Settings.removePendingMmsRecord(applicationContext, recordKey)
                                            }

                                            ReceiveResult.RETRYABLE_ERROR -> {
                                                hasRetryableFailure = true
                                            }
                                        }
                                    }
                                } finally {
                                    MmsInboxReader.releaseMmsId(applicationContext, mms.id, markProcessed = markProcessed)
                                }
                            }

                            is MmsLookupResult.AlreadyProcessed -> {
                                Settings.markNotificationKeyProcessed(applicationContext, recordKey)
                                Settings.removePendingMmsRecord(applicationContext, recordKey)
                            }

                            is MmsLookupResult.ReadError -> {
                                hasRetryableFailure = true
                            }

                            is MmsLookupResult.NotReady -> {
                                // Still waiting for user/carrier download.
                            }
                        }
                    } finally {
                        MmsInboxReader.releasePendingKey(recordKey)
                    }
                }
            }

            if (isObserverRun) {
                // Append the next ContentUri observer run (never REPLACE ourselves), and on transient failure
                // also schedule a network-only retry job so recovery does not wait for another MMS provider event.
                schedulePendingMmsSyncIfNeeded(
                    context = applicationContext,
                    checkImmediately = hasRetryableFailure,
                    immediateDelaySeconds = 15L,
                    armObserverPolicy = ExistingWorkPolicy.APPEND_OR_REPLACE
                )
                return Result.success()
            }

            if (hasRetryableFailure) {
                return Result.retry()
            }

            schedulePendingMmsSyncIfNeeded(
                context = applicationContext,
                checkImmediately = false,
                armObserverPolicy = ExistingWorkPolicy.KEEP
            )
            return Result.success()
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

            return when (HttpSmsApiService.create(applicationContext).receiveWithResult(request)) {
                ReceiveResult.SUCCESS -> {
                    cleanupTempAttachments(attachmentsData)
                    Result.success()
                }

                ReceiveResult.CLIENT_ERROR -> {
                    cleanupTempAttachments(attachmentsData)
                    Result.failure()
                }

                ReceiveResult.RETRYABLE_ERROR -> Result.retry()
            }
        }

        private fun cleanupTempAttachments(attachmentsData: Array<String>?) {
            attachmentsData?.forEach {
                val path = it.split("|", limit = 3)[0]
                val file = File(path)
                if (file.exists()) {
                    file.delete()
                }
            }
        }
    }
}
