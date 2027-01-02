package com.httpsms

import android.Manifest
import android.content.Intent
import android.content.SharedPreferences
import android.content.pm.PackageManager
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.provider.Settings.ACTION_APPLICATION_DETAILS_SETTINGS
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.activity.result.contract.ActivityResultContracts
import androidx.activity.viewModels
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.lifecycle.lifecycleScope
import androidx.preference.PreferenceManager
import com.httpsms.ui.messages.MessagesScreen
import com.httpsms.ui.messages.MessagesViewModel
import com.httpsms.ui.messages.MessengerAccess
import com.httpsms.ui.messages.MessengerActions
import com.httpsms.ui.messages.Setup
import com.httpsms.ui.messages.externalDraft
import com.httpsms.ui.messages.setup
import kotlinx.coroutines.launch
import kotlinx.coroutines.Dispatchers

/** Opens local history or a draft. External compose intents never authorize a send. */
class MessagesActivity : ComponentActivity() {
    private val model: MessagesViewModel by viewModels()
    private var connected by mutableStateOf(false)
    private var reconnect by mutableStateOf(false)
    private var offerAlerts by mutableStateOf(false)
    private var contacts by mutableStateOf(false)
    private var roleUnavailable = false
    private val changes = SharedPreferences.OnSharedPreferenceChangeListener { _, _ -> refreshCloud() }

    private val permissionRequest = registerForActivityResult(ActivityResultContracts.RequestMultiplePermissions()) {
        refreshAccess()
    }
    private val roleRequest = registerForActivityResult(ActivityResultContracts.StartActivityForResult()) {
        refreshAccess()
        if (model.setup == Setup.Permissions) requestAccess()
    }
    private val notifications = registerForActivityResult(ActivityResultContracts.RequestPermission()) {
        offerAlerts = false
    }
    private val contactRequest = registerForActivityResult(ActivityResultContracts.RequestPermission()) {
        contacts = it
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        enableEdgeToEdge()
        if (savedInstanceState == null) route(intent)
        lifecycleScope.launch {
            SmsAccess.roleChanges.collect { refreshAccess() }
        }
        setContent {
            MessagesScreen(
                model, MessengerAccess(connected, reconnect, offerAlerts, contacts),
                MessengerActions(
                    onAccess = ::requestAccess,
                    onSettings = {
                        startActivity(Intent(ACTION_APPLICATION_DETAILS_SETTINGS, Uri.fromParts("package", packageName, null)))
                    },
                    onAlerts = {
                        if (Build.VERSION.SDK_INT >= 33) notifications.launch(Manifest.permission.POST_NOTIFICATIONS)
                    },
                    onContacts = { contactRequest.launch(Manifest.permission.READ_CONTACTS) },
                    onCloud = { openCloud() },
                    onAccessChanged = ::refreshAccess
                )
            )
        }
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        refreshAccess()
        route(intent)
    }

    private fun route(intent: Intent) {
        // Consume once. Never accept an external picture, SIM selection or send command.
        setIntent(Intent(this, MessagesActivity::class.java))
        if (intent.action == Intent.ACTION_SENDTO) {
            val extra = runCatching {
                (intent.getCharSequenceExtra("sms_body") ?: intent.getCharSequenceExtra(Intent.EXTRA_TEXT))?.toString()
            }.getOrNull()
            model.open(null, externalDraft(intent.dataString.orEmpty(), extra))
        } else {
            val thread = runCatching { intent.getLongExtra("thread_id", -1) }.getOrDefault(-1)
            if (thread > 0) model.open(thread) else model.inbox()
        }
    }

    override fun onResume() {
        super.onResume()
        refreshAccess()
        model.resumed = true
        PreferenceManager.getDefaultSharedPreferences(this).registerOnSharedPreferenceChangeListener(changes)
        CloudTasks.resume(this)
        refreshCloud()
        contacts = checkSelfPermission(Manifest.permission.READ_CONTACTS) == PackageManager.PERMISSION_GRANTED
        offerAlerts = Build.VERSION.SDK_INT >= 33 &&
            checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED
    }

    override fun onPause() {
        model.resumed = false
        MessageAlerts.display(null)
        PreferenceManager.getDefaultSharedPreferences(this).unregisterOnSharedPreferenceChangeListener(changes)
        super.onPause()
    }

    private fun refreshCloud() {
        connected = CloudSession.connected(this)
        reconnect = Settings.reconnectRequired(this) || CloudRegistration.legacyDirect(this)
    }

    private fun refreshAccess() {
        val available = SmsAccess.available(this)
        val held = available && SmsAccess.isDefault(this)
        val role = !held && !roleUnavailable && runCatching { SmsAccess.roleIntent(this) }.getOrNull() != null
        model.access(setup(available, held, held && SmsAccess.missingPermissions(this).isEmpty(), role))
        lifecycleScope.launch(Dispatchers.IO) {
            if (held) runCatching { InboundWorker.reconcile(applicationContext) }
            runCatching { ForwardWorker.reconcile(applicationContext) }
        }
        if (!held) MessageAlerts.clearAll(this)
    }

    private fun requestAccess() {
        refreshAccess()
        when (model.setup) {
            Setup.Role -> if (runCatching { roleRequest.launch(checkNotNull(SmsAccess.roleIntent(this))) }.isFailure) {
                roleUnavailable = true
                refreshAccess()
            }
            Setup.Permissions -> if (SmsAccess.isDefault(this)) {
                permissionRequest.launch(SmsAccess.missingPermissions(this))
            }
            else -> Unit
        }
    }
}
