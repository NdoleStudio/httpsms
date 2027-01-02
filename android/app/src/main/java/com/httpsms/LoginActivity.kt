package com.httpsms

import android.content.Intent
import android.content.SharedPreferences
import android.os.Bundle
import android.telephony.TelephonyManager
import android.widget.Toast
import androidx.activity.compose.setContent
import androidx.activity.result.contract.ActivityResultContracts
import androidx.activity.viewModels
import androidx.appcompat.app.AppCompatActivity
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.preference.PreferenceManager
import com.httpsms.ui.login.LoginScreen
import com.httpsms.ui.login.LoginViewModel
import com.httpsms.ui.messages.CloudPage
import com.journeyapps.barcodescanner.ScanContract
import com.journeyapps.barcodescanner.ScanOptions

/** Gates Cloud screens on role and permission changes independently of the local inbox. */
abstract class CloudActivity : AppCompatActivity() {
    protected fun backToMessages() {
        if (isTaskRoot) startActivity(Intent(this, MessagesActivity::class.java))
        finish()
    }

    private val changes = SharedPreferences.OnSharedPreferenceChangeListener { _, key ->
        if (key == CloudSession.KEY && !isFinishing) sessionChanged()
    }

    override fun onStart() {
        super.onStart()
        PreferenceManager.getDefaultSharedPreferences(this).registerOnSharedPreferenceChangeListener(changes)
    }

    override fun onStop() {
        PreferenceManager.getDefaultSharedPreferences(this).unregisterOnSharedPreferenceChangeListener(changes)
        super.onStop()
    }

    private val permissions = registerForActivityResult(ActivityResultContracts.RequestMultiplePermissions()) {
        if (SmsAccess.gatewayAllowed(this)) accessGranted()
        else notice("Cloud is paused. Allow the missing permissions in Android settings to continue.")
    }
    private val role = registerForActivityResult(ActivityResultContracts.StartActivityForResult()) {
        if (SmsAccess.isDefault(this)) requestAccess()
        else notice("Make httpSMS the default SMS app to use Cloud.")
    }

    protected fun requestAccess() {
        when {
            !SmsAccess.available(this) -> notice("Messaging isn't supported on this device.")
            SmsAccess.play && !SmsAccess.isDefault(this) -> {
                val intent = SmsAccess.roleIntent(this)
                if (intent == null || runCatching { role.launch(intent) }.isFailure) {
                    notice("The default SMS role isn't available on this device.")
                }
            }
            !SmsAccess.gatewayAllowed(this) -> permissions.launch(SmsAccess.missingPermissions(this))
            else -> accessGranted()
        }
    }

    protected fun notice(message: String) = Toast.makeText(this, message, Toast.LENGTH_LONG).show()
    protected abstract fun accessGranted()
    protected abstract fun sessionChanged()
}

/** Connects the optional Cloud gateway without changing local message history. */
class LoginActivity : CloudActivity() {
    private val viewModel: LoginViewModel by viewModels()
    private val barcodeLauncher = registerForActivityResult(ScanContract()) {
        it.contents?.let(viewModel::onApiKeyChange)
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        CloudTasks.resume(this)
        viewModel.initialize(this)
        setContent {
            CloudPage(::backToMessages) {
                val state by viewModel.uiState.collectAsState()
                LaunchedEffect(state.loginSuccess) {
                    if (state.loginSuccess) showDashboard()
                }
                LoginScreen(
                    viewModel,
                    onQrScanClick = {
                        barcodeLauncher.launch(ScanOptions().setPrompt("Scan a QR code")
                            .setBeepEnabled(true).setOrientationLocked(false).setCameraId(0))
                    },
                    onLoginClick = { requestAccess() },
                    onCancel = ::backToMessages
                )
            }
        }
    }

    override fun onResume() {
        super.onResume()
        if (CloudSession.connected(this)) showDashboard() else viewModel.detect(this)
    }

    private fun showDashboard() {
        if (isFinishing || !CloudSession.connected(this)) return
        openCloud()
        finish()
    }

    override fun sessionChanged() = showDashboard()

    override fun accessGranted() {
        if (CloudSession.connected(this)) return showDashboard()
        if (viewModel.detect(this)) {
            CloudTasks.resume(this)
            notice("Check your SIM numbers before connecting.")
            return
        }
        val country = runCatching { getSystemService(TelephonyManager::class.java)?.networkCountryIso }
            .getOrNull().orEmpty().ifBlank { resources.configuration.locales[0].country }
        viewModel.login(applicationContext, country.uppercase())
    }
}
