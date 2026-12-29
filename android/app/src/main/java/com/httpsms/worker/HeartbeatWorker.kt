package com.httpsms.worker

import android.content.Context
import androidx.work.Worker
import androidx.work.WorkerParameters
import com.httpsms.CloudTasks
import com.httpsms.CloudSession
import com.httpsms.ForwardWorker
import com.httpsms.SendResultReceiver

/** Resumes eligible Cloud work only for the session that scheduled the heartbeat. */
class HeartbeatWorker(context: Context, parameters: WorkerParameters) : Worker(context, parameters) {
    override fun doWork(): Result {
        val session = inputData.getString(CloudSession.KEY) ?: return Result.success()
        if (!CloudSession.accepts(applicationContext, session)) return Result.success()
        runCatching { ForwardWorker.reconcile(applicationContext) }
        // Late carrier reports can arrive long after staging cleanup, including in direct gateway-only mode.
        runCatching { SendResultReceiver.reconcileReports(applicationContext, session) }
        CloudTasks.refresh(applicationContext, session)
        CloudTasks.heartbeat(applicationContext, session)
        return Result.success()
    }
}
