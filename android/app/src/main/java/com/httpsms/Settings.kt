package com.httpsms

import android.content.Context
import android.os.BatteryManager
import androidx.preference.PreferenceManager
import timber.log.Timber
import java.net.URI
import java.time.ZoneOffset
import java.time.ZonedDateTime
import java.time.format.DateTimeFormatter

internal enum class GatewayFeature { ACTIVE, INCOMING, CALLS }

object Settings {
    private const val SESSION = CloudSession.KEY
    private const val START = "cloud.start"
    private const val DISTRIBUTION = "cloud.distribution"
    private const val RECONNECT = "cloud.reconnect"
    private const val SUBSCRIPTION = "cloud.subscription."
    private const val SETTINGS_SIM1_PHONE_NUMBER = "SETTINGS_SIM1_PHONE_NUMBER"
    private const val SETTINGS_SIM2_PHONE_NUMBER = "SETTINGS_SIM2_PHONE_NUMBER"
    private const val SETTINGS_SIM1_ACTIVE = "SETTINGS_SIM1_ACTIVE_STATUS"
    private const val SETTINGS_SIM2_ACTIVE = "SETTINGS_SIM2_ACTIVE_STATUS"
    private const val SETTINGS_SIM1_INCOMING_ACTIVE = "SETTINGS_SIM1_INCOMING_ACTIVE"
    private const val SETTINGS_SIM2_INCOMING_ACTIVE = "SETTINGS_SIM2_INCOMING_ACTIVE"
    private const val SETTINGS_SIM1_INCOMING_CALL_ACTIVE = "SETTINGS_SIM1_INCOMING_CALL_ACTIVE"
    private const val SETTINGS_SIM2_INCOMING_CALL_ACTIVE = "SETTINGS_SIM2_INCOMING_CALL_ACTIVE"
    private const val SETTINGS_DEBUG_LOG_ENABLED = "SETTINGS_DEBUG_LOG_ENABLED"
    private const val SETTINGS_API_KEY = "SETTINGS_API_KEY"
    private const val SETTINGS_SERVER_URL = "SETTINGS_SERVER_URL"
    private const val SETTINGS_FCM_TOKEN = "SETTINGS_FCM_TOKEN"
    private const val SETTINGS_USER_ID = "SETTINGS_USER_ID"
    private const val SETTINGS_FCM_TOKEN_UPDATE_TIMESTAMP = "SETTINGS_FCM_TOKEN_UPDATE_TIMESTAMP"
    private const val SETTINGS_HEARTBEAT_TIMESTAMP = "SETTINGS_HEARTBEAT_TIMESTAMP"
    private const val SETTINGS_ENCRYPTION_KEY = "SETTINGS_ENCRYPTION_KEY"
    private const val SETTINGS_ENCRYPT_RECEIVED_MESSAGES = "SETTINGS_ENCRYPT_RECEIVED_MESSAGES"
    private const val SETTINGS_PROCESSED_MMS_IDS = "SETTINGS_PROCESSED_MMS_IDS"
    private const val SETTINGS_PROCESSED_MMS_KEYS = "SETTINGS_PROCESSED_MMS_KEYS"
    private const val SETTINGS_PENDING_MMS_RECORDS = "SETTINGS_PENDING_MMS_RECORDS"
    private const val SETTINGS_MMS_BASELINE_ID_PREFIX = "SETTINGS_MMS_BASELINE_ID_"
    private const val SETTINGS_MMS_SIM_BASELINE_ID_PREFIX = "SETTINGS_MMS_SIM_BASELINE_ID_"
    private const val SETTINGS_MMS_FORWARDING_ENABLED_AT_PREFIX = "SETTINGS_MMS_FORWARDING_ENABLED_AT_"

    private fun prefs(context: Context) = PreferenceManager.getDefaultSharedPreferences(context)

    private fun featureKey(sim: String, feature: GatewayFeature): String {
        require(sim == Constants.SIM1 || sim == Constants.SIM2)
        return when (feature) {
            GatewayFeature.ACTIVE -> if (sim == Constants.SIM1) SETTINGS_SIM1_ACTIVE else SETTINGS_SIM2_ACTIVE
            GatewayFeature.INCOMING -> if (sim == Constants.SIM1) SETTINGS_SIM1_INCOMING_ACTIVE else SETTINGS_SIM2_INCOMING_ACTIVE
            GatewayFeature.CALLS -> if (sim == Constants.SIM1) SETTINGS_SIM1_INCOMING_CALL_ACTIVE else SETTINGS_SIM2_INCOMING_CALL_ACTIVE
        }
    }

    // The toggle and its cutoff must survive together. Re-enabling cannot revive queued work.
    internal fun setFeature(context: Context, sim: String, feature: GatewayFeature, enabled: Boolean) {
        if (feature == GatewayFeature.CALLS && SmsAccess.play) return
        val key = featureKey(sim, feature)
        val prefs = prefs(context)
        if (prefs.getBoolean(key, feature != GatewayFeature.CALLS) == enabled) return
        val edit = prefs.edit().putBoolean(key, enabled).putLong("$key.since", System.currentTimeMillis() + 1)
        if (feature == GatewayFeature.ACTIVE) edit.remove(SETTINGS_FCM_TOKEN_UPDATE_TIMESTAMP)
        edit.apply()
    }

    internal fun since(context: Context, sim: String, feature: GatewayFeature): Long {
        fun cutoff(scope: GatewayFeature) = prefs(context).getLong("${featureKey(sim, scope)}.since", 0)
        return maxOf(cutoff(GatewayFeature.ACTIVE), cutoff(feature))
    }

    internal fun distribution(context: Context) = prefs(context).getString(DISTRIBUTION, null)

    internal fun session(context: Context): SessionStamp? {
        val prefs = prefs(context)
        if (distribution(context) != BuildConfig.FLAVOR) return null
        val id = prefs.getString(SESSION, null) ?: return null
        val start = prefs.getLong(START, 0)
        return SessionStamp(id, start).takeIf { start > 0 && id.isNotBlank() }
    }

    internal fun reconnectRequired(context: Context) = prefs(context).getBoolean(RECONNECT, false)

    internal fun registered(context: Context): Map<Int, Int> = buildMap {
        for (slot in 0..1) {
            val sub = prefs(context).getInt("$SUBSCRIPTION$slot", -1)
            if (sub >= 0) put(slot, sub)
        }
    }

    internal fun saveCloud(context: Context, config: CloudConfig, user: String, token: String, stamp: SessionStamp) {
        val edit = prefs(context).edit()
            .putString(SETTINGS_API_KEY, config.key)
            .putString(SETTINGS_SERVER_URL, config.server.toString())
            .putString(SETTINGS_USER_ID, user)
            .putString(SETTINGS_FCM_TOKEN, token)
            .putLong(SETTINGS_FCM_TOKEN_UPDATE_TIMESTAMP, stamp.startedAt)
            .putString(SETTINGS_SIM1_PHONE_NUMBER, config.numbers[0])
            .putString(SETTINGS_SIM2_PHONE_NUMBER, config.numbers[1])
            .putString(DISTRIBUTION, BuildConfig.FLAVOR)
            .remove(RECONNECT)
            .putString(SESSION, stamp.id)
            .putLong(START, stamp.startedAt)
        for (slot in 0..1) {
            edit.putInt("$SUBSCRIPTION$slot", config.subscriptions[slot] ?: -1)
        }
        edit.apply()
    }

    internal fun rotateSession(context: Context, stamp: SessionStamp) {
        prefs(context).edit().putString(SESSION, stamp.id).putLong(START, stamp.startedAt)
            .remove(SETTINGS_FCM_TOKEN_UPDATE_TIMESTAMP).apply()
    }

    internal fun saveToken(context: Context, token: String) {
        prefs(context).edit().putString(SETTINGS_FCM_TOKEN, token)
            .putLong(SETTINGS_FCM_TOKEN_UPDATE_TIMESTAMP, System.currentTimeMillis()).apply()
    }

    internal fun clearCloud(context: Context, reconnect: Boolean) {
        val edit = prefs(context).edit()
        listOf(
            SESSION, START, "${SUBSCRIPTION}0", "${SUBSCRIPTION}1", SETTINGS_API_KEY,
            SETTINGS_SIM1_PHONE_NUMBER, SETTINGS_SIM2_PHONE_NUMBER, SETTINGS_USER_ID,
            SETTINGS_SERVER_URL, SETTINGS_FCM_TOKEN, SETTINGS_FCM_TOKEN_UPDATE_TIMESTAMP,
            SETTINGS_HEARTBEAT_TIMESTAMP, SETTINGS_ENCRYPTION_KEY, SETTINGS_ENCRYPT_RECEIVED_MESSAGES,
            SETTINGS_SIM1_ACTIVE, SETTINGS_SIM2_ACTIVE, SETTINGS_SIM1_INCOMING_ACTIVE,
            SETTINGS_SIM2_INCOMING_ACTIVE, SETTINGS_SIM1_INCOMING_CALL_ACTIVE,
            SETTINGS_SIM2_INCOMING_CALL_ACTIVE, SETTINGS_DEBUG_LOG_ENABLED
        ).forEach { edit.remove(it) }
        for (sim in listOf(Constants.SIM1, Constants.SIM2)) {
            for (feature in GatewayFeature.entries) edit.remove("${featureKey(sim, feature)}.since")
        }
        edit.putBoolean(RECONNECT, reconnect).putString(DISTRIBUTION, BuildConfig.FLAVOR).apply()
    }

    internal fun getPhoneNumber(context: Context, sim: String) = when (sim) {
        Constants.SIM1 -> getSIM1PhoneNumber(context)
        Constants.SIM2 -> getSIM2PhoneNumber(context)
        else -> ""
    }

    internal fun getSIM1PhoneNumber(context: Context) = prefs(context).getString(SETTINGS_SIM1_PHONE_NUMBER, null).orEmpty()
    internal fun getSIM2PhoneNumber(context: Context) = prefs(context).getString(SETTINGS_SIM2_PHONE_NUMBER, null).orEmpty()

    fun getFcmTokenLastUpdateTimestamp(context: Context): Long {
        Timber.d(Settings::getFcmTokenLastUpdateTimestamp.name)

        val timestamp = PreferenceManager
            .getDefaultSharedPreferences(context)
            .getLong(this.SETTINGS_FCM_TOKEN_UPDATE_TIMESTAMP,0)

        Timber.d("SETTINGS_FCM_TOKEN_UPDATE_TIMESTAMP: [$timestamp]")
        return timestamp
    }


    fun isIncomingMessageEnabled(context: Context, sim: String): Boolean {
        var setting = this.SETTINGS_SIM1_INCOMING_ACTIVE
        if (sim == Constants.SIM2) {
            setting = this.SETTINGS_SIM2_INCOMING_ACTIVE
        }
        val activeStatus = PreferenceManager
            .getDefaultSharedPreferences(context)
            .getBoolean(setting,true)

        Timber.d("SETTINGS_${sim}_INCOMING_ACTIVE: [$activeStatus]")
        return activeStatus
    }

    fun isIncomingCallEventsEnabled(context: Context, sim: String): Boolean {
        if (SmsAccess.play) return false
        var setting = this.SETTINGS_SIM1_INCOMING_CALL_ACTIVE
        if (sim == Constants.SIM2) {
            setting = this.SETTINGS_SIM2_INCOMING_CALL_ACTIVE
        }
        val activeStatus = PreferenceManager
            .getDefaultSharedPreferences(context)
            .getBoolean(setting,false)

        Timber.d("SETTINGS_${sim}_INCOMING_CALL_ACTIVE: [$activeStatus]")
        return activeStatus
    }


    fun isDebugLogEnabled(context: Context) : Boolean {
        return PreferenceManager
            .getDefaultSharedPreferences(context)
            .getBoolean(this.SETTINGS_DEBUG_LOG_ENABLED, false)
    }

    fun setDebugLogEnabled(context: Context, status: Boolean) {
        Timber.d(Settings::setDebugLogEnabled.name)

        PreferenceManager.getDefaultSharedPreferences(context)
            .edit()
            .putBoolean(this.SETTINGS_DEBUG_LOG_ENABLED, status)
            .apply()
    }

    fun setEncryptReceivedMessages(context: Context, status: Boolean) {
        Timber.d(Settings::setEncryptReceivedMessages.name)

        PreferenceManager.getDefaultSharedPreferences(context)
            .edit()
            .putBoolean(this.SETTINGS_ENCRYPT_RECEIVED_MESSAGES, status)
            .apply()
    }

    fun encryptReceivedMessages(context: Context): Boolean {
        Timber.d(Settings::encryptReceivedMessages.name)

        val encryptReceivedMessages = PreferenceManager
            .getDefaultSharedPreferences(context)
            .getBoolean(this.SETTINGS_ENCRYPT_RECEIVED_MESSAGES,false)

        Timber.d("SETTINGS_ENCRYPT_RECEIVED_MESSAGES: [$encryptReceivedMessages]")
        return encryptReceivedMessages && !getEncryptionKey(context).isNullOrEmpty()
    }

    fun setEncryptionKey(context: Context, key: String?) {
        Timber.d(Settings::setEncryptionKey.name)

        PreferenceManager.getDefaultSharedPreferences(context)
            .edit()
            .putString(this.SETTINGS_ENCRYPTION_KEY, key)
            .apply()
    }

    fun getEncryptionKey(context: Context): String? {
        Timber.d(Settings::getEncryptionKey.name)

        return PreferenceManager
            .getDefaultSharedPreferences(context)
            .getString(this.SETTINGS_ENCRYPTION_KEY, "")
    }


    fun getActiveStatus(context: Context, sim: String): Boolean {
        var setting = this.SETTINGS_SIM1_ACTIVE
        if (sim == Constants.SIM2) {
            setting = this.SETTINGS_SIM2_ACTIVE
        }
        val activeStatus = PreferenceManager
            .getDefaultSharedPreferences(context)
            .getBoolean(setting,true)

        return activeStatus && getPhoneNumber(context, sim).isNotBlank()
    }

    fun isLoggedIn(context: Context): Boolean {
       return CloudSession.id(context) != null
    }

    fun isDualSIM(context: Context): Boolean {
        return getSIM1PhoneNumber(context) != "" && getSIM2PhoneNumber(context) != ""
    }

    internal fun getApiKeyOrDefault(context: Context) = prefs(context).getString(SETTINGS_API_KEY, null).orEmpty()

    fun isCharging(context: Context): Boolean {
        val myBatteryManager = context.getSystemService(Context.BATTERY_SERVICE) as BatteryManager
        return myBatteryManager.isCharging
    }

    fun getUserID(context:Context): String  {
        val userID = PreferenceManager
            .getDefaultSharedPreferences(context)
            .getString(this.SETTINGS_USER_ID,null)
        return userID ?: ""
    }

    fun getServerUrlOrDefault(context:Context): URI {
        val urlString = prefs(context).getString(SETTINGS_SERVER_URL, null) ?: "https://api.httpsms.com"
        return URI(urlString)
    }

    internal fun getFcmToken(context: Context) = prefs(context).getString(SETTINGS_FCM_TOKEN, null)

    fun getHeartbeatTimestamp(context: Context): Long {
        Timber.d(Settings::getHeartbeatTimestamp.name)

        val timestamp = PreferenceManager
            .getDefaultSharedPreferences(context)
            .getLong(this.SETTINGS_HEARTBEAT_TIMESTAMP,0)

        Timber.d("SETTINGS_HEARTBEAT_TIMESTAMP: [$timestamp]")
        return timestamp
    }

    fun currentTimestamp(): String {
        return DateTimeFormatter.ofPattern(Constants.TIMESTAMP_PATTERN).format(
            ZonedDateTime.now(ZoneOffset.UTC)
        ).replace("+", "Z")
    }


    fun setHeartbeatTimestampAsync(context: Context, timestamp: Long) {
        Timber.d(Settings::setHeartbeatTimestampAsync.name)

        PreferenceManager.getDefaultSharedPreferences(context)
            .edit()
            .putLong(this.SETTINGS_HEARTBEAT_TIMESTAMP, timestamp)
            .apply()
    }

    @Synchronized
    fun getProcessedMmsIds(context: Context, nowMillis: Long = System.currentTimeMillis()): Set<Long> {
        val prefs = PreferenceManager.getDefaultSharedPreferences(context)
        val raw = prefs.getString(this.SETTINGS_PROCESSED_MMS_IDS, null) ?: return emptySet()
        val active = MmsParser.deserializeProcessedMmsLedger(raw, nowMillis)
        val serialized = MmsParser.serializeProcessedMmsLedger(active)
        if (serialized != raw) {
            prefs.edit().putString(this.SETTINGS_PROCESSED_MMS_IDS, serialized).apply()
        }
        return active.keys
    }

    @Synchronized
    fun markMmsProcessed(context: Context, mmsId: Long, nowMillis: Long = System.currentTimeMillis()) {
        val prefs = PreferenceManager.getDefaultSharedPreferences(context)
        val existing = MmsParser.deserializeProcessedMmsLedger(
            prefs.getString(this.SETTINGS_PROCESSED_MMS_IDS, null),
            nowMillis
        )
        val updated = MmsParser.recordProcessedMmsId(existing, mmsId, nowMillis)
        prefs.edit()
            .putString(this.SETTINGS_PROCESSED_MMS_IDS, MmsParser.serializeProcessedMmsLedger(updated))
            .apply()
    }

    @Synchronized
    fun isNotificationKeyProcessed(context: Context, uniqueKey: String, nowMillis: Long = System.currentTimeMillis()): Boolean {
        val prefs = PreferenceManager.getDefaultSharedPreferences(context)
        val raw = prefs.getString(this.SETTINGS_PROCESSED_MMS_KEYS, null) ?: return false
        val active = MmsParser.deserializeProcessedKeys(raw, nowMillis)
        val serialized = MmsParser.serializeProcessedKeys(active)
        if (serialized != raw) {
            prefs.edit().putString(this.SETTINGS_PROCESSED_MMS_KEYS, serialized).apply()
        }
        return uniqueKey in active
    }

    @Synchronized
    fun markNotificationKeyProcessed(context: Context, uniqueKey: String, nowMillis: Long = System.currentTimeMillis()) {
        val prefs = PreferenceManager.getDefaultSharedPreferences(context)
        val existing = MmsParser.deserializeProcessedKeys(
            prefs.getString(this.SETTINGS_PROCESSED_MMS_KEYS, null),
            nowMillis
        )
        val updated = existing + (uniqueKey to nowMillis)
        prefs.edit()
            .putString(this.SETTINGS_PROCESSED_MMS_KEYS, MmsParser.serializeProcessedKeys(updated))
            .apply()
    }

    @Synchronized
    fun getPendingMmsRecords(context: Context, nowMillis: Long = System.currentTimeMillis()): List<PendingMmsRecord> {
        val prefs = PreferenceManager.getDefaultSharedPreferences(context)
        val raw = prefs.getString(this.SETTINGS_PENDING_MMS_RECORDS, null) ?: return emptyList()
        val parsed = PendingMmsRecord.deserializeList(raw)
        val active = PendingMmsRecord.pruneExpired(parsed, nowMillis)
        if (active.size != parsed.size) {
            prefs.edit()
                .putString(this.SETTINGS_PENDING_MMS_RECORDS, PendingMmsRecord.serializeList(active))
                .apply()
        }
        return active
    }

    @Synchronized
    fun getPendingMmsRecord(context: Context, uniqueKey: String, nowMillis: Long = System.currentTimeMillis()): PendingMmsRecord? {
        return getPendingMmsRecords(context, nowMillis).firstOrNull { it.uniqueKey() == uniqueKey }
    }

    @Synchronized
    fun addPendingMmsRecord(context: Context, record: PendingMmsRecord, nowMillis: Long = System.currentTimeMillis()): PendingMmsRecord {
        val prefs = PreferenceManager.getDefaultSharedPreferences(context)
        val active = getPendingMmsRecords(context, nowMillis)
        val (effective, updated) = PendingMmsRecord.upsertPreservingExisting(active, record)
        if (updated != active) {
            prefs.edit()
                .putString(this.SETTINGS_PENDING_MMS_RECORDS, PendingMmsRecord.serializeList(updated))
                .apply()
        }
        return effective
    }

    @Synchronized
    fun tryBindPendingMmsId(
        context: Context,
        uniqueKey: String,
        candidate: MmsInboxCandidate,
        usedSenderFallback: Boolean,
        nowMillis: Long = System.currentTimeMillis()
    ): PendingMmsRecord? {
        val prefs = PreferenceManager.getDefaultSharedPreferences(context)
        val active = getPendingMmsRecords(context, nowMillis)
        val result = PendingMmsRecord.tryBindMmsId(active, uniqueKey, candidate, usedSenderFallback)
            ?: return null
        val (bound, updated) = result
        if (updated != active) {
            prefs.edit()
                .putString(this.SETTINGS_PENDING_MMS_RECORDS, PendingMmsRecord.serializeList(updated))
                .apply()
        }
        return bound
    }

    @Synchronized
    fun getMmsInboxBaselineId(context: Context, subscriptionId: Int): Long {
        return PreferenceManager.getDefaultSharedPreferences(context)
            .getLong("${this.SETTINGS_MMS_BASELINE_ID_PREFIX}$subscriptionId", -1L)
    }

    @Synchronized
    fun seedMmsInboxBaselineIdIfAbsent(context: Context, subscriptionId: Int, latestMmsId: Long) {
        if (latestMmsId < 0L) return
        val prefs = PreferenceManager.getDefaultSharedPreferences(context)
        val key = "${this.SETTINGS_MMS_BASELINE_ID_PREFIX}$subscriptionId"
        if (!prefs.contains(key)) {
            prefs.edit().putLong(key, latestMmsId).apply()
        }
    }

    @Synchronized
    fun advanceMmsInboxBaselineId(context: Context, subscriptionId: Int, latestMmsId: Long) {
        if (latestMmsId < 0L) return
        val prefs = PreferenceManager.getDefaultSharedPreferences(context)
        val key = "${this.SETTINGS_MMS_BASELINE_ID_PREFIX}$subscriptionId"
        val current = prefs.getLong(key, -1L)
        if (latestMmsId > current) {
            prefs.edit().putLong(key, latestMmsId).apply()
        }
    }

    @Synchronized
    fun getMmsSimBaselineId(context: Context, sim: String): Long {
        return PreferenceManager.getDefaultSharedPreferences(context)
            .getLong("${this.SETTINGS_MMS_SIM_BASELINE_ID_PREFIX}$sim", -1L)
    }

    @Synchronized
    fun advanceMmsSimBaselineId(context: Context, sim: String, latestMmsId: Long) {
        if (latestMmsId < 0L) return
        val prefs = PreferenceManager.getDefaultSharedPreferences(context)
        val key = "${this.SETTINGS_MMS_SIM_BASELINE_ID_PREFIX}$sim"
        val current = prefs.getLong(key, -1L)
        if (latestMmsId > current) {
            prefs.edit().putLong(key, latestMmsId).apply()
        }
    }

    @Synchronized
    fun getMmsForwardingEnabledAtMillis(context: Context, sim: String): Long {
        return maxOf(CloudSession.startedAt(context), prefs(context)
            .getLong("${this.SETTINGS_MMS_FORWARDING_ENABLED_AT_PREFIX}$sim", 0L))
    }

    @Synchronized
    fun recordMmsForwardingActivated(context: Context, sim: String, nowMillis: Long = System.currentTimeMillis()) {
        val prefs = PreferenceManager.getDefaultSharedPreferences(context)
        prefs.edit()
            .putLong("${this.SETTINGS_MMS_FORWARDING_ENABLED_AT_PREFIX}$sim", nowMillis)
            .apply()
    }

    @Synchronized
    fun hasPendingMmsRecord(context: Context, uniqueKey: String, nowMillis: Long = System.currentTimeMillis()): Boolean {
        return getPendingMmsRecord(context, uniqueKey, nowMillis) != null
    }

    fun getAccountFingerprint(context: Context): String {
        return CloudSession.id(context).orEmpty()
    }

    @Synchronized
    fun clearPendingMmsRecords(context: Context) {
        val prefs = PreferenceManager.getDefaultSharedPreferences(context)
        val editor = prefs.edit()
            .remove(this.SETTINGS_PENDING_MMS_RECORDS)
            .remove(this.SETTINGS_PROCESSED_MMS_KEYS)
        prefs.all.keys
            .filter {
                it.startsWith(this.SETTINGS_MMS_BASELINE_ID_PREFIX) ||
                    it.startsWith(this.SETTINGS_MMS_SIM_BASELINE_ID_PREFIX) ||
                    it.startsWith(this.SETTINGS_MMS_FORWARDING_ENABLED_AT_PREFIX)
            }
            .forEach { editor.remove(it) }
        editor.apply()
    }

    @Synchronized
    fun removePendingMmsRecord(context: Context, uniqueKey: String, nowMillis: Long = System.currentTimeMillis()) {
        val prefs = PreferenceManager.getDefaultSharedPreferences(context)
        val active = getPendingMmsRecords(context, nowMillis)
        val updated = active.filter { it.uniqueKey() != uniqueKey }
        if (updated.size != active.size) {
            prefs.edit()
                .putString(this.SETTINGS_PENDING_MMS_RECORDS, PendingMmsRecord.serializeList(updated))
                .apply()
        }
    }
}
