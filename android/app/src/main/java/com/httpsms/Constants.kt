package com.httpsms

class Constants {
    companion object {
        const val KEY_MESSAGE_ID = "KEY_MESSAGE_ID"
        const val KEY_MESSAGE_FROM = "KEY_MESSAGE_FROM"
        const val KEY_MESSAGE_TO = "KEY_MESSAGE_TO"
        const val KEY_MESSAGE_SIM = "KEY_MESSAGE_SIM"
        const val KEY_MESSAGE_CONTENT = "KEY_MESSAGE_CONTENT"
        const val KEY_MESSAGE_TIMESTAMP = "KEY_MESSAGE_TIMESTAMP"
        const val KEY_MESSAGE_REASON = "KEY_MESSAGE_REASON"
        const val KEY_MESSAGE_ENCRYPTED = "KEY_MESSAGE_ENCRYPTED"
        const val KEY_MESSAGE_ATTACHMENTS = "KEY_MESSAGE_ATTACHMENTS"
        const val KEY_MMS_TRANSACTION_ID = "KEY_MMS_TRANSACTION_ID"
        const val KEY_MMS_CONTENT_LOCATION = "KEY_MMS_CONTENT_LOCATION"
        const val KEY_MMS_SUBSCRIPTION_ID = "KEY_MMS_SUBSCRIPTION_ID"
        const val KEY_MMS_MAX_EXISTING_ID = "KEY_MMS_MAX_EXISTING_ID"
        const val KEY_MMS_RECEIVED_AT_MS = "KEY_MMS_RECEIVED_AT_MS"
        const val KEY_MMS_ACCOUNT_FINGERPRINT = "KEY_MMS_ACCOUNT_FINGERPRINT"
        const val KEY_MMS_SYNC_IS_OBSERVER = "KEY_MMS_SYNC_IS_OBSERVER"
        const val TAG_PENDING_MMS_WORK = "TAG_PENDING_MMS_WORK"


        const val KEY_HEARTBEAT_ID = "KEY_HEARTBEAT_ID"

        const val SIM1 = "SIM1"
        const val SIM2 = "SIM2"

        const val TIMESTAMP_PATTERN = "yyyy-MM-dd'T'HH:mm:ss.SSS'000000'ZZZZZ"

        const val MAX_MESSAGE_CONTENT_LENGTH = 2048
        const val MAX_MMS_ATTACHMENT_COUNT = 10
        const val MAX_MMS_ATTACHMENT_SIZE: Long = (3L * 1024 * 1024) / 2
        // Keep base64-encoded attachments + JSON framing safely below Fiber's default 4 MiB body limit.
        const val MAX_MMS_TOTAL_ENCODED_ATTACHMENT_SIZE: Long = 3_800_000L
        const val MAX_MMS_TOTAL_ATTACHMENT_SIZE: Long = 2_850_000L
        const val PENDING_MMS_TTL_MS: Long = 7L * 24 * 60 * 60 * 1000
    }
}
