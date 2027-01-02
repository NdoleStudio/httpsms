package com.httpsms

import android.content.Intent
import android.net.Uri
import android.os.Bundle
import android.provider.Settings as ProviderSettings
import androidx.activity.compose.setContent
import androidx.activity.viewModels
import com.httpsms.ui.main.MainScreen
import com.httpsms.ui.main.MainViewModel
import com.httpsms.ui.messages.CloudPage

/** Hosts the Cloud dashboard and redirects disconnected sessions to registration. */
class MainActivity : CloudActivity() {
    private val viewModel: MainViewModel by viewModels()

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        if (!CloudSession.connected(this)) {
            openCloud()
            finish()
            return
        }
        LogzTree.install(applicationContext)
        setContent {
            CloudPage(::backToMessages) {
                MainScreen(
                    viewModel,
                    onSettingsClick = { startActivity(Intent(this, SettingsActivity::class.java)) },
                    onSmsPermissionClick = { requestAccess() },
                    onBatteryOptimizationClick = {
                        val intent = Intent(ProviderSettings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS,
                            Uri.parse("package:$packageName"))
                        if (runCatching { startActivity(intent) }.isFailure) notice("Battery settings unavailable")
                    },
                    onHeartbeatClick = {
                        viewModel.sendHeartbeat(this) { error ->
                            if (CloudSession.connected(this)) notice(error ?: "Heartbeat sent successfully")
                            else reconnect()
                        }
                    }
                )
            }
        }
    }

    override fun onResume() {
        super.onResume()
        if (!isFinishing) accessGranted()
    }

    override fun accessGranted() {
        CloudTasks.resume(this)
        sessionChanged()
    }

    override fun sessionChanged() {
        if (isFinishing) return
        if (!CloudSession.connected(this)) return reconnect()
        viewModel.updateState(this, getString(R.string.app_version, BuildConfig.VERSION_NAME))
    }

    private fun reconnect() {
        if (isFinishing) return
        if (Settings.reconnectRequired(this)) openCloud()
        finish()
    }
}
