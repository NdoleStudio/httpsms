package com.httpsms.ui.messages

import androidx.compose.foundation.isSystemInDarkTheme
import androidx.compose.foundation.layout.*
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowBack
import androidx.compose.material3.*
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import com.httpsms.R

@Composable
internal fun CloudPage(back: () -> Unit, content: @Composable () -> Unit) {
    MaterialTheme(colorScheme = if (isSystemInDarkTheme()) night else day) {
        Surface(Modifier.fillMaxSize()) {
            Column(Modifier.safeDrawingPadding().imePadding()) {
                Row(Modifier.heightIn(min = 64.dp).padding(start = 6.dp), verticalAlignment = Alignment.CenterVertically) {
                    IconButton(back) {
                        Icon(Icons.AutoMirrored.Filled.ArrowBack, stringResource(R.string.back_to_inbox))
                    }
                    Text(stringResource(R.string.cloud), fontSize = 22.sp)
                }
                content()
            }
        }
    }
}
