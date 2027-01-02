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
import com.google.firebase.messaging.FirebaseMessagingService
import com.google.firebase.messaging.RemoteMessage
import java.util.UUID

private fun Context.enabledSub(sim: String, time: Long) =
    if (sim in listOf(Constants.SIM1, Constants.SIM2) && Settings.getActiveStatus(this, sim) &&
        time >= Settings.since(this, sim, GatewayFeature.ACTIVE)) CloudSession.subscription(this, sim) else null

private fun SendPush.allowed(context: Context) = eligible(
    CloudSession.id(context), CloudSession.startedAt(context),
    context.enabledSub(Constants.SIM1, time), context.enabledSub(Constants.SIM2, time)
)

class MyFirebaseMessagingService : FirebaseMessagingService() {
    override fun onMessageReceived(remoteMessage: RemoteMessage) {
        val session = CloudSession.id(this) ?: return
        val time = minOf(remoteMessage.sentTime, System.currentTimeMillis())
        val push = SendPush(session, time,
            enabledSub(Constants.SIM1, time) ?: -1, enabledSub(Constants.SIM2, time) ?: -1)
        if (!push.allowed(this)) return
        if (remoteMessage.data.containsKey(Constants.KEY_HEARTBEAT_ID)) {
            Thread { CloudTasks.heartbeat(applicationContext, session) }.start()
            return
        }
        val id = remoteMessage.data[Constants.KEY_MESSAGE_ID] ?: return
        if (runCatching { UUID.fromString(id).toString() }.getOrNull() != id) return
        val request = OneTimeWorkRequestBuilder<SendSmsWorker>()
            .setConstraints(Constraints.Builder().setRequiredNetworkType(NetworkType.CONNECTED).build())
            .setInputData(workDataOf(
                CloudSession.KEY to session, Constants.KEY_MESSAGE_ID to id, Constants.KEY_MESSAGE_TIMESTAMP to push.time,
                Constants.SIM1 to push.first, Constants.SIM2 to push.second
            )).addTag(CloudSession.TAG).build()
        WorkManager.getInstance(this).enqueueUniqueWork("send.$session.$id", ExistingWorkPolicy.KEEP, request)
    }

    override fun onNewToken(token: String) {
        val session = CloudSession.id(applicationContext) ?: return
        CloudTasks.refresh(applicationContext, session, token)
    }

    /** Fetches a pending API send only while its original session and subscription are valid. */
    class SendSmsWorker(context: Context, params: WorkerParameters) : Worker(context, params) {
        override fun doWork(): Result {
            val context = applicationContext
            val session = inputData.getString(CloudSession.KEY) ?: return Result.success()
            val id = inputData.getString(Constants.KEY_MESSAGE_ID) ?: return Result.success()
            val push = SendPush(session, inputData.getLong(Constants.KEY_MESSAGE_TIMESTAMP, 0),
                inputData.getInt(Constants.SIM1, -1), inputData.getInt(Constants.SIM2, -1))
            if (!push.allowed(context)) return Result.success()
            val message = try {
                HttpSmsApiService.create(context, session) { push.allowed(context) }.getOutstandingMessage(id)
                    ?: return Result.success()
            } catch (_: Exception) {
                // No carrier handoff has happened yet. Only this lookup may be retried.
                return if (push.allowed(context)) Result.retry() else Result.success()
            }
            val ticket = push.ticket(id, message.sim, context.enabledSub(message.sim, push.time)) ?: return Result.success()
            if (!ticket.allowed(context) || message.id != id) return Result.success()
            if (message.owner != Settings.getPhoneNumber(context, message.sim)) return Result.success()
            val activeSince = maxOf(CloudSession.startedAt(context),
                Settings.since(context, message.sim, GatewayFeature.ACTIVE))
            if (!freshRequest(message.requestReceivedAt, activeSince)) return Result.success()
            try {
                val api = HttpSmsApiService.create(context, session) { ticket.allowed(context) }
                val content = apiContent(message.content, message.encrypted, Settings.getEncryptionKey(context),
                    message.attachments.orEmpty(), api::downloadAttachment)
                MessageSender.sendApi(context, ticket, message.contact, content)
            } catch (_: Exception) {
                if (ticket.allowed(context)) SendResultReceiver.reject(context, ticket)
            }
            return Result.success()
        }
    }
}
