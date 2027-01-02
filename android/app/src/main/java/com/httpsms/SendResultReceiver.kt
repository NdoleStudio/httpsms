package com.httpsms

import android.app.Activity
import android.content.BroadcastReceiver
import android.content.ContentUris
import android.content.Context
import android.content.Intent
import android.provider.Telephony.Mms
import android.provider.Telephony.Sms
import android.telephony.SmsManager
import android.telephony.SmsMessage
import androidx.core.content.contentValuesOf
import androidx.work.Constraints
import androidx.work.ExistingWorkPolicy
import androidx.work.NetworkType
import androidx.work.OneTimeWorkRequestBuilder
import androidx.work.WorkManager
import androidx.work.Worker
import androidx.work.WorkerParameters
import androidx.work.workDataOf
import com.google.android.mms.pdu_alt.PduHeaders
import com.google.android.mms.pdu_alt.SendConf
import java.util.UUID
import java.util.concurrent.TimeUnit

private const val SEND_TOKEN = "token"

private data class CarrierResult(
    val index: Int, val report: Boolean, val success: Boolean, val reason: String
)

internal fun mmsAccepted(token: String, data: ByteArray?): Boolean {
    if (data == null) return true
    val confirmation = MmsParser.decode(data) as? SendConf ?: return false
    return confirmation.responseStatus == PduHeaders.RESPONSE_STATUS_OK &&
        confirmation.transactionId?.toString(Charsets.UTF_8) == token
}

/** Records carrier callbacks by send token and part before updating the provider or Cloud. */
class SendResultReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        val path = intent.data?.pathSegments ?: return
        if (path.size != 3) return
        val (token, part, kind) = path
        val index = part.toIntOrNull() ?: return
        val code = resultCode
        val pending = goAsync()
        Thread {
            try {
                val success = outcome(intent, token, kind, code == Activity.RESULT_OK)
                if (success != null) {
                    result(context, token, CarrierResult(index, kind == "delivery", success, failureReason(kind, code)))
                }
            } catch (_: Exception) {
                // A durable progress update can still be reconciled after provider or scheduler failure.
            } finally {
                pending.finish()
            }
        }.start()
    }

    private fun outcome(intent: Intent, token: String, kind: String, ok: Boolean): Boolean? = when (kind) {
        "sent" -> ok
        "delivery" -> {
            val format = intent.getStringExtra("format")
            val status = if (ok && format != null) intent.getByteArrayExtra("pdu")?.let {
                SmsMessage.createFromPdu(it, format)?.status
            } else null
            deliverySuccess(ok, status, format)
        }
        "mms" -> ok && mmsAccepted(token, intent.getByteArrayExtra(SmsManager.EXTRA_MMS_DATA))
        else -> null
    }

    private fun failureReason(kind: String, code: Int) = if (kind == "mms") "MMS_ERROR:$code" else when (code) {
        SmsManager.RESULT_ERROR_GENERIC_FAILURE -> "GENERIC_FAILURE"
        SmsManager.RESULT_ERROR_NO_SERVICE -> "NO_SERVICE"
        SmsManager.RESULT_ERROR_NULL_PDU -> "NULL_PDU"
        SmsManager.RESULT_ERROR_RADIO_OFF -> "RADIO_OFF"
        SmsManager.RESULT_ERROR_LIMIT_EXCEEDED -> "LIMIT_EXCEEDED"
        else -> "UNKNOWN:$code"
    }

    /** Serializes carrier progress with recovery of provider writes and Cloud reports. */
    companion object {
        internal fun reject(context: Context, ticket: SendTicket) {
            val token = UUID.randomUUID().toString()
            val failed = SendRecord(token, false, ticket, SendProgress.start(1))
            if (MessageLedger.get(context).reserveSend(context, failed)) {
                failed(context, token, "MESSAGE_PREPARATION_FAILED")
            }
        }

        internal fun scheduleRecovery(context: Context, token: String) {
            // Only reconcile state and expire staging data. Never re-submit an uncertain send.
            val cleanup = OneTimeWorkRequestBuilder<SendRecoveryWorker>()
                .setInputData(workDataOf(SEND_TOKEN to token))
                .setInitialDelay(sendTimeout, TimeUnit.MILLISECONDS).build()
            WorkManager.getInstance(context).enqueue(cleanup).result.get()
        }

        internal fun failed(context: Context, token: String, reason: String) =
            result(context, token, CarrierResult(0, report = false, success = false, reason = reason))

        @Synchronized
        private fun result(context: Context, token: String, outcome: CarrierResult) {
            val ledger = MessageLedger.get(context)
            val record = ledger.send(token) ?: return
            if (outcome.report && record.mms) return
            val state = record.progress.record(outcome.index, outcome.report, outcome.success,
                System.currentTimeMillis(), outcome.reason)
            if (state == record.progress) return
            ledger.saveProgress(token, state)
            if (record.ticket?.access(context) == ReportAccess.REVOKED) ledger.reported(token, 2)
            if (state.sentAt != 0L) recover(context, token)
        }

        @Synchronized
        internal fun recover(context: Context, token: String) {
            val record = MessageLedger.get(context).send(token) ?: return
            if (record.interruptedBeforeHandoff()) {
                MessageSender.recoverPreparation(context, record)
                failed(context, token, "MESSAGE_PREPARATION_INTERRUPTED")
                return
            }
            if (record.mms) SmsManagerService.pduFile(context, token).delete()
            if (record.progress.sentAt == 0L) return
            try {
                updateProvider(context, record)
            } finally {
                val ticket = record.ticket
                if (ticket != null && record.nextEvent() != null && ticket.access(context) != ReportAccess.REVOKED) {
                    enqueueReport(context, record, ExistingWorkPolicy.APPEND_OR_REPLACE)
                }
            }
        }

        private fun enqueueReport(context: Context, record: SendRecord, policy: ExistingWorkPolicy) {
            val ticket = record.ticket ?: return
            val request = OneTimeWorkRequestBuilder<SendStatusWorker>()
                .setInputData(workDataOf(SEND_TOKEN to record.token, CloudSession.KEY to ticket.session))
                .setConstraints(Constraints.Builder().setRequiredNetworkType(NetworkType.CONNECTED).build())
                .addTag(CloudSession.TAG).build()
            WorkManager.getInstance(context).enqueueUniqueWork("report.${record.token}", policy, request).result.get()
        }

        internal fun reconcileReports(context: Context, session: String) {
            if (!CloudSession.accepts(context, session)) return
            val records = MessageLedger.get(context).pendingReports(session)
            recoverReports(session, records, { it.allowed(context) }) {
                runCatching { enqueueReport(context, it, ExistingWorkPolicy.KEEP) }
            }
        }

        @Synchronized
        internal fun reconcile(context: Context) {
            if (!context.localAccess()) return
            val ledger = MessageLedger.get(context)
            for (token in ledger.interruptedSends()) {
                runCatching { recover(context, token) }
            }
            for (token in ledger.pendingUpdates()) {
                runCatching { ledger.send(token)?.let { updateProvider(context, it) } }
            }
        }

        private fun updateProvider(context: Context, record: SendRecord) {
            val count = record.progress.events().size
            if (record.row < 0 || count <= record.applied || !context.localAccess()) return
            val identity = MessageStore.identity(context, record.mms, record.row)
            val box = record.providerBox(identity)
            if (box != null) {
                val uri = if (record.mms) Mms.CONTENT_URI else Sms.CONTENT_URI
                val values = if (record.mms) contentValuesOf("msg_box" to box) else {
                    val status = when {
                        box == 5 || '-' in record.progress.delivery -> Sms.STATUS_FAILED
                        count == 2 -> Sms.STATUS_COMPLETE
                        else -> Sms.STATUS_PENDING
                    }
                    contentValuesOf("type" to box, "status" to status)
                }
                check(context.localAccess())
                check(context.contentResolver.update(ContentUris.withAppendedId(uri, record.row), values, null, null) == 1)
            }
            MessageLedger.get(context).applied(record.token, count)
        }
    }
}

/** Reconciles a send after the callback window without reissuing it to the carrier. */
class SendRecoveryWorker(context: Context, params: WorkerParameters) : Worker(context, params) {
    override fun doWork(): Result {
        val token = inputData.getString(SEND_TOKEN) ?: return Result.failure()
        return try {
            SendResultReceiver.recover(applicationContext, token)
            Result.success()
        } catch (_: Exception) {
            if (runAttemptCount < 4) Result.retry() else Result.failure()
        }
    }
}

/** Resumes ordered status reports from the last acknowledged event. */
class SendStatusWorker(context: Context, params: WorkerParameters) : Worker(context, params) {
    override fun doWork(): Result {
        val context = applicationContext
        val token = inputData.getString(SEND_TOKEN) ?: return Result.success()
        val ledger = MessageLedger.get(context)
        val record = ledger.send(token) ?: return Result.success()
        val ticket = record.ticket ?: return Result.success()
        if (ticket.session != inputData.getString(CloudSession.KEY)) return Result.success()
        when (ticket.access(context)) {
            ReportAccess.PAUSED -> return Result.retry()
            ReportAccess.REVOKED -> return Result.success()
            ReportAccess.READY -> Unit
        }
        val api = HttpSmsApiService.create(context, ticket.session) { ticket.allowed(context) }
        val done = record.report({ ticket.allowed(context) }, { event ->
            try {
                api.sendEvent(ticket.id, event)
            } catch (_: Exception) {
                false
            }
        }, { ledger.reported(token, it) })
        return if (done && ticket.access(context) != ReportAccess.PAUSED) Result.success() else Result.retry()
    }
}
