package com.httpsms

import android.content.Context
import android.os.BatteryManager
import androidx.preference.PreferenceManager
import timber.log.Timber
import java.net.URI
import java.time.ZoneOffset
import java.time.ZonedDateTime
import java.time.format.DateTimeFormatter

object Settings {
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

    fun getPhoneNumber(context:Context, sim: String): String {
        if (sim == Constants.SIM2) {
            return getSIM2PhoneNumber(context)
        }
        return getSIM1PhoneNumber(context)
    }

    fun getSIM1PhoneNumber(context: Context): String {
        Timber.d(Settings::getSIM1PhoneNumber.name)

        val owner = PreferenceManager
            .getDefaultSharedPreferences(context)
            .getString(this.SETTINGS_SIM1_PHONE_NUMBER, null)

        if (owner == null) {
            Timber.i("cannot get owner from preference [${this.SETTINGS_SIM1_PHONE_NUMBER}]")
            return ""
        }

        Timber.d("SETTINGS_SIM1_PHONE_NUMBER: [$owner]")
        return owner
    }

    fun getSIM2PhoneNumber(context: Context): String {
        Timber.d(Settings::getSIM2PhoneNumber.name)

        val owner = PreferenceManager
            .getDefaultSharedPreferences(context)
            .getString(this.SETTINGS_SIM2_PHONE_NUMBER, null)

        if (owner == null) {
            Timber.i("cannot get owner from preference [${this.SETTINGS_SIM2_PHONE_NUMBER}]")
            return ""
        }

        Timber.d("SETTINGS_SIM2_PHONE_NUMBER: [$owner]")
        return owner
    }

    fun hasOwner(context: Context): Boolean {
        return getSIM1PhoneNumber(context) != ""
    }

    fun getFcmTokenLastUpdateTimestamp(context: Context): Long {
        Timber.d(Settings::getFcmTokenLastUpdateTimestamp.name)

        val timestamp = PreferenceManager
            .getDefaultSharedPreferences(context)
            .getLong(this.SETTINGS_FCM_TOKEN_UPDATE_TIMESTAMP,0)

        Timber.d("SETTINGS_FCM_TOKEN_UPDATE_TIMESTAMP: [$timestamp]")
        return timestamp
    }


    fun setFcmTokenLastUpdateTimestampAsync(context: Context, timestamp: Long) {
        Timber.d(Settings::setFcmTokenLastUpdateTimestampAsync.name)

        PreferenceManager.getDefaultSharedPreferences(context)
            .edit()
            .putLong(this.SETTINGS_FCM_TOKEN_UPDATE_TIMESTAMP, timestamp)
            .apply()
    }

    fun setSIM1PhoneNumber(context: Context, owner: String?) {
        Timber.d(Settings::setSIM1PhoneNumber.name)

        PreferenceManager.getDefaultSharedPreferences(context)
            .edit()
            .putString(this.SETTINGS_SIM1_PHONE_NUMBER, owner)
            .apply()
    }

    fun setSIM2PhoneNumber(context: Context, owner: String?) {
        Timber.d(Settings::setSIM2PhoneNumber.name)

        PreferenceManager.getDefaultSharedPreferences(context)
            .edit()
            .putString(this.SETTINGS_SIM2_PHONE_NUMBER, owner)
            .apply()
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

    fun setIncomingCallEventsEnabled(context: Context, sim: String, enabled: Boolean) {
        var setting = this.SETTINGS_SIM1_INCOMING_CALL_ACTIVE
        if (sim == Constants.SIM2) {
            setting = this.SETTINGS_SIM2_INCOMING_CALL_ACTIVE
        }

        PreferenceManager.getDefaultSharedPreferences(context)
            .edit()
            .putBoolean(setting, enabled)
            .apply()
    }


    fun isDebugLogEnabled(context: Context) : Boolean {
        Timber.d(Settings::isDebugLogEnabled.name)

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

    fun setIncomingActiveSIM1(context: Context, status: Boolean) {
        Timber.d(Settings::setIncomingActiveSIM1.name)

        PreferenceManager.getDefaultSharedPreferences(context)
            .edit()
            .putBoolean(this.SETTINGS_SIM1_INCOMING_ACTIVE, status)
            .apply()

        if (status) {
            recordMmsForwardingActivated(context, Constants.SIM1)
        }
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

    fun setIncomingActiveSIM2(context: Context, status: Boolean) {
        Timber.d(Settings::setIncomingActiveSIM2.name)

        PreferenceManager.getDefaultSharedPreferences(context)
            .edit()
            .putBoolean(this.SETTINGS_SIM2_INCOMING_ACTIVE, status)
            .apply()

        if (status) {
            recordMmsForwardingActivated(context, Constants.SIM2)
        }
    }


    fun getActiveStatus(context: Context, sim: String): Boolean {
        var setting = this.SETTINGS_SIM1_ACTIVE
        if (sim == Constants.SIM2) {
            setting = this.SETTINGS_SIM2_ACTIVE
        }
        var activeStatus = PreferenceManager
            .getDefaultSharedPreferences(context)
            .getBoolean(setting,true)

        if (sim == Constants.SIM2) {
            activeStatus = activeStatus && isDualSIM(context)
        }

        Timber.d("SETTINGS_${sim}_ACTIVE: [$activeStatus]")
        return activeStatus
    }

    fun setActiveStatusAsync(context: Context, status: Boolean, sim: String) {
        Timber.d(Settings::setActiveStatusAsync.name)

        var setting = this.SETTINGS_SIM1_ACTIVE
        if (sim == Constants.SIM2) {
            setting = this.SETTINGS_SIM2_ACTIVE
        }

        PreferenceManager.getDefaultSharedPreferences(context)
            .edit()
            .putBoolean(setting, status)
            .apply()

        if (status) {
            recordMmsForwardingActivated(context, sim)
        }
    }

    fun isLoggedIn(context: Context): Boolean {
       return getApiKey(context) != null && hasOwner(context)
    }

    fun isDualSIM(context: Context): Boolean {
        return getSIM1PhoneNumber(context) != "" && getSIM2PhoneNumber(context) != ""
    }

    private fun getApiKey(context: Context): String?{
        Timber.d(Settings::getApiKey.name)

        val apiKey = PreferenceManager
            .getDefaultSharedPreferences(context)
            .getString(this.SETTINGS_API_KEY,null)

        Timber.d("SETTINGS_API_KEY: [$apiKey]")
        return apiKey
    }

    fun getApiKeyOrDefault(context:Context): String {
        return getApiKey(context) ?: ""
    }

    fun isCharging(context: Context): Boolean {
        val myBatteryManager = context.getSystemService(Context.BATTERY_SERVICE) as BatteryManager
        return myBatteryManager.isCharging
    }

    fun setUserID(context:Context, userID: String?) {
        Timber.d(Settings::setUserID.name)
        PreferenceManager.getDefaultSharedPreferences(context)
            .edit()
            .putString(this.SETTINGS_USER_ID, userID)
            .apply()
    }

    // getUserID don't log here as this will create recursion on the LogTail sink
    fun getUserID(context:Context): String  {
        val userID = PreferenceManager
            .getDefaultSharedPreferences(context)
            .getString(this.SETTINGS_USER_ID,null)
        return userID ?: ""
    }

    fun getServerUrlOrDefault(context:Context): URI {
        val urlString = getServerUrl(context) ?: "https://api.httpsms.com"
        return URI(urlString)
    }

    private fun getServerUrl(context: Context): String? {
        Timber.d(Settings::getServerUrl.name)

        val serverUrl = PreferenceManager
            .getDefaultSharedPreferences(context)
            .getString(this.SETTINGS_SERVER_URL,null)

        Timber.d("SETTINGS_SERVER_URL: [$serverUrl]")
        return serverUrl
    }

    fun setServerUrlAsync(context: Context, serverURL: String?) {
        Timber.d(Settings::SETTINGS_SERVER_URL.name)

        PreferenceManager.getDefaultSharedPreferences(context)
            .edit()
            .putString(this.SETTINGS_SERVER_URL, serverURL)
            .apply()
    }

    fun setApiKeyAsync(context: Context, apiKey: String?) {
        Timber.d(Settings::setApiKeyAsync.name)

        PreferenceManager.getDefaultSharedPreferences(context)
            .edit()
            .putString(this.SETTINGS_API_KEY, apiKey)
            .apply()
    }

    fun getFcmToken(context: Context): String?{
        Timber.d(Settings::getFcmToken.name)

        val activeStatus = PreferenceManager
            .getDefaultSharedPreferences(context)
            .getString(this.SETTINGS_FCM_TOKEN,null)

        Timber.d("SETTINGS_FCM_TOKEN: [$activeStatus]")
        return activeStatus
    }

    fun setFcmTokenAsync(context: Context, apiKey: String) {
        Timber.d(Settings::setApiKeyAsync.name)

        PreferenceManager.getDefaultSharedPreferences(context)
            .edit()
            .putString(this.SETTINGS_FCM_TOKEN, apiKey)
            .apply()
    }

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
        return PreferenceManager.getDefaultSharedPreferences(context)
            .getLong("${this.SETTINGS_MMS_FORWARDING_ENABLED_AT_PREFIX}$sim", 0L)
    }

    @Synchronized
    fun recordMmsForwardingActivated(context: Context, sim: String, nowMillis: Long = System.currentTimeMillis()) {
        val prefs = PreferenceManager.getDefaultSharedPreferences(context)
        prefs.edit()
            .putLong("${this.SETTINGS_MMS_FORWARDING_ENABLED_AT_PREFIX}$sim", nowMillis)
            .apply()
        val latest = MmsInboxReader.getLatestInboxMmsId(context, subscriptionId = -1)
        advanceMmsSimBaselineId(context, sim = sim, latestMmsId = latest)
    }

    @Synchronized
    fun hasPendingMmsRecord(context: Context, uniqueKey: String, nowMillis: Long = System.currentTimeMillis()): Boolean {
        return getPendingMmsRecord(context, uniqueKey, nowMillis) != null
    }

    fun getAccountFingerprint(context: Context): String {
        return MmsParser.computeAccountFingerprint(
            serverUrl = getServerUrlOrDefault(context).toString(),
            apiKey = getApiKeyOrDefault(context)
        )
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
