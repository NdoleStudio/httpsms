package com.httpsms.worker

import android.content.Context
import androidx.work.Worker
import androidx.work.WorkerParameters
import com.httpsms.CloudSession

class HeartbeatWorker(context: Context, parameters: WorkerParameters) : Worker(context, parameters) {
    override fun doWork(): Result {
        val session = inputData.getString(CloudSession.KEY)
        if (!CloudSession.accepts(applicationContext, session)) return Result.success()
        CloudSession.refresh(applicationContext)
        CloudSession.heartbeat(applicationContext, session)
        return Result.success()
    }
}

class MigrateCloudWorker(context: Context, parameters: WorkerParameters) : Worker(context, parameters) {
    override fun doWork() = when (CloudSession.migrate(applicationContext)) {
        CloudSession.LoginResult.RETRY -> Result.retry()
        else -> Result.success()
    }
}
