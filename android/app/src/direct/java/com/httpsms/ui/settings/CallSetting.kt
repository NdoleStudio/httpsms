package com.httpsms.ui.settings

import android.Manifest
import android.content.pm.PackageManager
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.platform.LocalContext
import com.httpsms.CloudSession

@Composable
internal fun CallSetting(sim: String, checked: Boolean, change: (Boolean) -> Unit) {
    val context = LocalContext.current
    var generation by rememberSaveable { mutableStateOf<String?>(null) }
    val launcher = rememberLauncherForActivityResult(ActivityResultContracts.RequestPermission()) { granted ->
        if (CloudSession.accepts(context, generation)) change(granted)
    }
    val permission = Manifest.permission.READ_CALL_LOG
    val granted = context.checkSelfPermission(permission) == PackageManager.PERMISSION_GRANTED
    SwitchSetting("Enable $sim missed call events", checked && granted, { enabled ->
        generation = CloudSession.id(context)
        if (!enabled || granted) change(enabled)
        else if (generation != null) launcher.launch(permission)
    })
}
