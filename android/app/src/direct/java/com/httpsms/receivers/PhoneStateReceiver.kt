package com.httpsms.receivers

import android.Manifest
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Build
import android.provider.CallLog
import android.telecom.TelecomManager
import android.telephony.TelephonyManager
import androidx.work.Constraints
import androidx.work.NetworkType
import androidx.work.OneTimeWorkRequestBuilder
import androidx.work.WorkManager
import androidx.work.Worker
import androidx.work.WorkerParameters
import androidx.work.workDataOf
import com.httpsms.CloudSession
import com.httpsms.Constants
import com.httpsms.GatewayFeature
import com.httpsms.HttpSmsApiService
import com.httpsms.Settings
import java.time.Instant
import java.time.ZoneOffset
import java.time.format.DateTimeFormatter

private fun enabled(context: Context, generation: String?, sim: String) =
    CloudSession.accepts(context, generation) &&
        context.checkSelfPermission(Manifest.permission.READ_CALL_LOG) == PackageManager.PERMISSION_GRANTED &&
        Settings.getActiveStatus(context, sim) && Settings.isIncomingCallEventsEnabled(context, sim)

/** Schedules missed-call reporting only for the Direct gateway’s active subscriptions. */
class PhoneStateReceiver : BroadcastReceiver() {
    @Suppress("DEPRECATION")
    override fun onReceive(context: Context, intent: Intent) {
        if (intent.action != TelephonyManager.ACTION_PHONE_STATE_CHANGED ||
            intent.getStringExtra(TelephonyManager.EXTRA_STATE) != TelephonyManager.EXTRA_STATE_IDLE) return
        val generation = CloudSession.id(context) ?: return
        val sims = listOf(Constants.SIM1, Constants.SIM2).filter { enabled(context, generation, it) }
        if (sims.isEmpty()) return
        val number = intent.getStringExtra(TelephonyManager.EXTRA_INCOMING_NUMBER) ?: return
        val pending = goAsync()
        Thread {
            try {
                // Android may send IDLE just before it writes the missed call.
                Thread.sleep(200)
                if (sims.any { enabled(context, generation, it) }) {
                    enqueue(context, generation, number, sims)
                }
            } catch (_: SecurityException) {
                // Permission was revoked while waiting for the call log.
            } finally {
                pending.finish()
            }
        }.start()
    }

    private fun enqueue(context: Context, generation: String, number: String, sims: List<String>) {
        if (context.checkSelfPermission(Manifest.permission.READ_PHONE_STATE) != PackageManager.PERMISSION_GRANTED ||
            context.checkSelfPermission(Manifest.permission.READ_CALL_LOG) != PackageManager.PERMISSION_GRANTED) return
        val columns = arrayOf(CallLog.Calls.NUMBER, CallLog.Calls.DATE, CallLog.Calls.TYPE, CallLog.Calls.PHONE_ACCOUNT_ID)
        context.contentResolver.query(CallLog.Calls.CONTENT_URI, columns, null, null, "${CallLog.Calls.DATE} DESC")
            ?.use { cursor ->
                if (!cursor.moveToFirst() || cursor.getString(0) != number ||
                    cursor.getInt(2) != CallLog.Calls.MISSED_TYPE) return
                val date = cursor.getLong(1)
                if (date < CloudSession.startedAt(context)) return
                val account = cursor.getString(3) ?: return
                val sub = if (Build.VERSION.SDK_INT >= 30) {
                    val handle = context.getSystemService(TelecomManager::class.java)
                        .callCapablePhoneAccounts.singleOrNull { it.id == account }
                    handle?.let { context.getSystemService(TelephonyManager::class.java)
                        .createForPhoneAccountHandle(it)?.subscriptionId }
                } else null
                val subscription = sub ?: account.toIntOrNull() ?: return
                val sim = sims.singleOrNull { CloudSession.subscription(context, it) == subscription } ?: return
                if (!enabled(context, generation, sim) || date < Settings.since(context, sim, GatewayFeature.CALLS)) return
                val timestamp = DateTimeFormatter.ofPattern(Constants.TIMESTAMP_PATTERN)
                    .format(Instant.ofEpochMilli(date).atZone(ZoneOffset.UTC))
                val work = OneTimeWorkRequestBuilder<MissedCallWorker>()
                    .setConstraints(Constraints.Builder().setRequiredNetworkType(NetworkType.CONNECTED).build())
                    .setInputData(workDataOf(
                        CloudSession.KEY to generation,
                        Constants.KEY_MESSAGE_FROM to number,
                        Constants.KEY_MESSAGE_SIM to sim,
                        "received" to date,
                        Constants.KEY_MESSAGE_TIMESTAMP to timestamp
                    )).addTag(CloudSession.TAG).build()
                WorkManager.getInstance(context).enqueue(work)
            }
    }

    /** Rechecks SIM and call-event consent before reporting a missed call. */
    class MissedCallWorker(context: Context, parameters: WorkerParameters) : Worker(context, parameters) {
        override fun doWork(): Result {
            val generation = inputData.getString(CloudSession.KEY) ?: return Result.failure()
            val sim = inputData.getString(Constants.KEY_MESSAGE_SIM) ?: return Result.failure()
            val caller = inputData.getString(Constants.KEY_MESSAGE_FROM) ?: return Result.failure()
            val timestamp = inputData.getString(Constants.KEY_MESSAGE_TIMESTAMP) ?: return Result.failure()
            val received = inputData.getLong("received", 0)
            fun permitted() = enabled(applicationContext, generation, sim) &&
                received >= Settings.since(applicationContext, sim, GatewayFeature.CALLS)
            if (!permitted()) return Result.success()
            val sent = runCatching {
                HttpSmsApiService.create(applicationContext, generation, ::permitted).sendMissedCallEvent(
                    sim, caller, Settings.getPhoneNumber(applicationContext, sim), timestamp
                )
            }.getOrDefault(false)
            return if (sent || !permitted()) Result.success() else Result.retry()
        }
    }
}
