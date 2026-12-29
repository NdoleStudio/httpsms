package com.httpsms.ui.main

import android.content.Context
import android.os.PowerManager
import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.httpsms.Constants
import com.httpsms.CloudTasks
import com.httpsms.CloudSession
import com.httpsms.Settings
import com.httpsms.SmsAccess
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.time.Instant
import java.time.ZoneId
import java.time.ZoneOffset
import java.time.ZonedDateTime
import java.time.format.DateTimeFormatter

data class MainUiState(
    val phoneNumberSIM1: String = "",
    val isActiveSIM1: Boolean = false,
    val phoneNumberSIM2: String = "",
    val isActiveSIM2: Boolean = false,
    val isDualSim: Boolean = false,
    val lastHeartbeatTime: String = "--",
    val isSmsPermissionGranted: Boolean = true,
    val isBatteryOptimizationDisabled: Boolean = true,
    val isHeartbeatLoading: Boolean = false,
    val appVersion: String = ""
) {
    val firstSlot get() = if (!isDualSim && phoneNumberSIM2.isNotBlank()) 2 else 1
}

class MainViewModel : ViewModel() {
    private val _uiState = MutableStateFlow(MainUiState())
    val uiState = _uiState.asStateFlow()

    fun updateState(context: Context, appVersion: String) {
        val phone1 = Settings.getSIM1PhoneNumber(context)
        val active1 = Settings.getActiveStatus(context, Constants.SIM1)
        val phone2 = Settings.getSIM2PhoneNumber(context)
        val active2 = Settings.getActiveStatus(context, Constants.SIM2)
        
        val timestamp = Settings.getHeartbeatTimestamp(context)
        val lastHeartbeat = if (timestamp == 0L) {
            "--"
        } else {
            val timestampZdt = ZonedDateTime.ofInstant(Instant.ofEpochMilli(timestamp), ZoneOffset.UTC)
            val localTime = timestampZdt.withZoneSameInstant(ZoneId.systemDefault())
            localTime.format(DateTimeFormatter.ofPattern("yyyy-MM-dd HH:mm:ss"))
        }

        val allGranted = CloudSession.id(context) != null

        val pm = context.getSystemService(Context.POWER_SERVICE) as PowerManager
        val batteryOptimized = pm.isIgnoringBatteryOptimizations(context.packageName)

        _uiState.value = _uiState.value.copy(
            phoneNumberSIM1 = phone1.ifBlank { phone2 },
            isActiveSIM1 = allGranted && if (phone1.isBlank()) active2 else active1,
            phoneNumberSIM2 = phone2,
            isActiveSIM2 = allGranted && active2,
            isDualSim = Settings.isDualSIM(context),
            lastHeartbeatTime = lastHeartbeat,
            isSmsPermissionGranted = allGranted,
            isBatteryOptimizationDisabled = SmsAccess.play || batteryOptimized,
            appVersion = appVersion
        )
    }

    fun sendHeartbeat(context: Context, onComplete: (String?) -> Unit) {
        val generation = CloudSession.id(context)
        _uiState.value = _uiState.value.copy(isHeartbeatLoading = true)
        
        viewModelScope.launch {
            val result = withContext(Dispatchers.IO) {
                if (CloudTasks.heartbeat(context, generation)) null
                else "Could not send heartbeat. Check your connection and enabled SIMs."
            }
            
            _uiState.value = _uiState.value.copy(isHeartbeatLoading = false)
            updateState(context, _uiState.value.appVersion)
            onComplete(result)
        }
    }
}
