package com.httpsms

import android.provider.Telephony

class ReceivedReceiver : DeliveryReceiver(Telephony.Sms.Intents.SMS_RECEIVED_ACTION, mms = false, observer = true)
