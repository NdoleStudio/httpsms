package com.httpsms

import android.provider.Telephony

/** Observes SMS on Direct installs only while another app owns delivery. */
class ReceivedReceiver : DeliveryReceiver(Telephony.Sms.Intents.SMS_RECEIVED_ACTION, mms = false, observer = true)
