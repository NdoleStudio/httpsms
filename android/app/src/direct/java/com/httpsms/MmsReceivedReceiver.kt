package com.httpsms

import android.provider.Telephony

/** Observes MMS notifications on Direct installs without taking ownership of the inbox. */
class MmsReceivedReceiver : DeliveryReceiver(Telephony.Sms.Intents.WAP_PUSH_RECEIVED_ACTION, mms = true, observer = true)
