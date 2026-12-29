package com.httpsms

import android.provider.Telephony

class MmsReceivedReceiver : DeliveryReceiver(Telephony.Sms.Intents.WAP_PUSH_RECEIVED_ACTION, mms = true, observer = true)
