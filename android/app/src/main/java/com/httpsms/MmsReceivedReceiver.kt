package com.httpsms

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent

class MmsReceivedReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        ReceivedReceiver().onReceive(context, intent)
    }
}
