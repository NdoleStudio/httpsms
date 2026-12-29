package com.httpsms.receivers

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.provider.Telephony
import com.httpsms.CloudSession

class BootReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        when (intent.action) {
            Intent.ACTION_BOOT_COMPLETED, Intent.ACTION_MY_PACKAGE_REPLACED -> CloudSession.resume(context)
            Telephony.Sms.Intents.ACTION_DEFAULT_SMS_PACKAGE_CHANGED -> CloudSession.roleChanged(context)
        }
    }
}
