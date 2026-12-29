package com.httpsms.receivers

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.provider.Telephony
import com.httpsms.CloudTasks
import com.httpsms.CloudSession
import com.httpsms.InboundWorker
import com.httpsms.MessageAlerts
import com.httpsms.SendResultReceiver
import com.httpsms.SmsAccess

class BootReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        when (intent.action) {
            Intent.ACTION_BOOT_COMPLETED, Intent.ACTION_MY_PACKAGE_REPLACED -> CloudTasks.resume(context)
            Telephony.Sms.Intents.ACTION_DEFAULT_SMS_PACKAGE_CHANGED -> {
                SmsAccess.roleChanges.tryEmit(Unit)
                if (!SmsAccess.isDefault(context)) MessageAlerts.clearAll(context)
                CloudSession.roleChanged(context)
            }
            else -> return
        }
        if (SmsAccess.isDefault(context)) {
            val pending = goAsync()
            Thread {
                try {
                    runCatching { InboundWorker.reconcile(context) }
                    runCatching { SendResultReceiver.reconcile(context) }
                } finally {
                    pending.finish()
                }
            }.start()
        }
    }
}
