package com.httpsms

import android.content.Context
import android.util.Log
import timber.log.Timber

/** Never pass raw messages, tags or exceptions (which can include SMS content) to a sink. */
internal class LogzTree private constructor(private val context: Context) : Timber.Tree() {
    companion object {
        @Synchronized
        fun install(context: Context) {
            if (Timber.forest().none { it is LogzTree }) Timber.plant(LogzTree(context.applicationContext))
        }
    }

    override fun log(priority: Int, tag: String?, message: String, t: Throwable?) {
        if (priority < Log.WARN || !Settings.isDebugLogEnabled(context)) return
        if (CloudSession.id(context) == null || !CloudSession.enabled(context)) return
        Log.println(priority, "httpSMS", "Cloud diagnostic: ${t?.javaClass?.simpleName ?: "warning"}")
    }
}
