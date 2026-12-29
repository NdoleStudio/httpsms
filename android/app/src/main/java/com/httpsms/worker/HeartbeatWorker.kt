package com.httpsms.worker

import android.content.Context
import androidx.work.Worker
import androidx.work.WorkerParameters
import com.httpsms.CloudSession
import com.httpsms.ForwardWorker
import com.httpsms.SendResultReceiver

class HeartbeatWorker(context: Context, parameters: WorkerParameters) : Worker(context, parameters) {
    override fun doWork(): Result {
        val session = inputData.getString(CloudSession.KEY) ?: return Result.success()
        if (!CloudSession.accepts(applicationContext, session)) return Result.success()
        runCatching { ForwardWorker.reconcile(applicationContext) }
        // Late carrier reports can arrive long after staging cleanup, including in direct gateway-only mode.
        runCatching { SendResultReceiver.reconcileReports(applicationContext, session) }
        CloudSession.refresh(applicationContext, session)
        CloudSession.heartbeat(applicationContext, session)
        return Result.success()
    }
}
