package com.httpsms.worker

import android.content.Context
import androidx.work.Worker
import androidx.work.WorkerParameters
import com.httpsms.CloudSession

class HeartbeatWorker(context: Context, parameters: WorkerParameters) : Worker(context, parameters) {
    override fun doWork(): Result {
        val session = inputData.getString(CloudSession.KEY) ?: return Result.success()
        if (!CloudSession.accepts(applicationContext, session)) return Result.success()
        CloudSession.refresh(applicationContext, session)
        CloudSession.heartbeat(applicationContext, session)
        return Result.success()
    }
}
