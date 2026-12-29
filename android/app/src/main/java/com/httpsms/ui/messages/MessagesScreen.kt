package com.httpsms.ui.messages

import android.text.format.DateFormat
import android.text.format.DateUtils
import androidx.activity.compose.BackHandler
import androidx.compose.foundation.background
import androidx.compose.foundation.Image
import androidx.compose.foundation.clickable
import androidx.compose.foundation.isSystemInDarkTheme
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowBack
import androidx.compose.material.icons.filled.Close
import androidx.compose.material.icons.filled.Menu
import androidx.compose.material.icons.outlined.*
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import com.httpsms.LocalMessage
import com.httpsms.R
import com.httpsms.SmsAccess
import kotlinx.coroutines.launch
import java.util.Date

private val day = lightColorScheme(
    primary = Color(0xFF145E9E), onPrimary = Color.White,
    primaryContainer = Color(0xFFD6EAFF), onPrimaryContainer = Color(0xFF003764),
    secondaryContainer = Color(0xFFE2EFFC), onSecondaryContainer = Color(0xFF154775),
    surface = Color.White, onSurface = Color(0xFF15212D),
    surfaceContainerLow = Color.White, surfaceContainer = Color(0xFFEDF1F5),
    onSurfaceVariant = Color(0xFF59687A)
)
private val night = darkColorScheme(
    primary = Color(0xFFA1CFFF), onPrimary = Color(0xFF062F53),
    primaryContainer = Color(0xFF154E80), onPrimaryContainer = Color(0xFFDAECFF),
    secondaryContainer = Color(0xFF243C53), onSecondaryContainer = Color(0xFFD7E9FF),
    surface = Color(0xFF10161D), onSurface = Color(0xFFE5EBF2),
    surfaceContainerLow = Color(0xFF141D26), surfaceContainer = Color(0xFF24303D),
    onSurfaceVariant = Color(0xFFB6C4D3)
)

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

@Composable
internal fun MessagesScreen(
    model: MessagesViewModel, connected: Boolean, reconnect: Boolean, offerAlerts: Boolean, contacts: Boolean,
    onAccess: () -> Unit, onSettings: () -> Unit, onAlerts: () -> Unit, onContacts: () -> Unit,
    onCloud: () -> Unit, onAccessChanged: () -> Unit
) {
    MaterialTheme(colorScheme = if (isSystemInDarkTheme()) night else day) {
        Surface(Modifier.fillMaxSize()) {
            val state = model.setup ?: return@Surface
            var dismissed by rememberSaveable { mutableStateOf(false) }
            if (state != Setup.Ready) {
                SetupScreen(state, connected, onAccess, onSettings, onCloud)
            } else {
                if (model.pendingDraft != null) {
                    AlertDialog(
                        onDismissRequest = { model.resolveReplacement(false) },
                        title = { Text(stringResource(R.string.replace_new_message)) },
                        confirmButton = {
                            TextButton({ model.resolveReplacement(true) }) { Text(stringResource(R.string.replace)) }
                        },
                        dismissButton = {
                            TextButton({ model.resolveReplacement(false) }) { Text(stringResource(android.R.string.cancel)) }
                        }
                    )
                }
                val editor = model.editor
                key(editor, model.visit) {
                    if (editor == null) {
                        Inbox(rememberHistory(model, null, contacts, onAccessChanged), connected, reconnect,
                            offerAlerts && !dismissed, contacts, onAlerts, { dismissed = true }, onContacts,
                            onCloud, { model.open(it) })
                    } else {
                        BackHandler { model.inbox() }
                        val history = editor.thread?.let { rememberHistory(model, it, contacts, onAccessChanged) }
                        Conversation(model, editor, history)
                    }
                }
            }
        }
    }
}

@Composable
private fun SetupScreen(state: Setup, connected: Boolean, onAccess: () -> Unit, onSettings: () -> Unit, onCloud: () -> Unit) {
    Column(Modifier.safeDrawingPadding().verticalScroll(rememberScrollState()).padding(28.dp),
        verticalArrangement = Arrangement.Center) {
        Icon(Icons.Outlined.ChatBubbleOutline, null, Modifier.size(48.dp), tint = MaterialTheme.colorScheme.primary)
        Spacer(Modifier.height(24.dp))
        Text(stringResource(R.string.messages), style = MaterialTheme.typography.headlineLarge)
        Spacer(Modifier.height(12.dp))
        val message = when (state) {
            Setup.Unsupported -> R.string.no_messaging
            Setup.Unavailable -> R.string.no_role
            Setup.Permissions -> R.string.permissions_explainer
            else -> R.string.default_explainer
        }
        Text(stringResource(message), color = MaterialTheme.colorScheme.onSurfaceVariant)
        Spacer(Modifier.height(28.dp))
        if (state == Setup.Role || state == Setup.Permissions) {
            Button(onAccess, Modifier.fillMaxWidth().heightIn(min = 52.dp)) {
                Text(stringResource(if (state == Setup.Role) R.string.make_default else R.string.allow_access))
            }
        }
        if (state == Setup.Permissions) {
            TextButton(onSettings, Modifier.fillMaxWidth()) { Text(stringResource(R.string.open_app_settings)) }
        }
        if (state.cloudOnly(SmsAccess.play)) {
            TextButton(onCloud, Modifier.fillMaxWidth()) {
                Text(stringResource(if (connected) R.string.cloud_dashboard else R.string.cloud_only))
            }
        }
    }
}

@Composable
private fun Inbox(
    history: Window, connected: Boolean, reconnect: Boolean, offerAlerts: Boolean, contacts: Boolean,
    onAlerts: () -> Unit, dismiss: () -> Unit, onContacts: () -> Unit, onCloud: () -> Unit, open: (Long?) -> Unit
) {
    val drawer = rememberDrawerState(DrawerValue.Closed)
    val scope = rememberCoroutineScope()
    val close = { scope.launch { drawer.close() }; Unit }
    ModalNavigationDrawer(drawerState = drawer, drawerContent = {
        ModalDrawerSheet(Modifier.fillMaxWidth(.84f)) {
            Row(Modifier.padding(24.dp), horizontalArrangement = Arrangement.spacedBy(12.dp),
                verticalAlignment = Alignment.CenterVertically) {
                Image(painterResource(R.drawable.logo_cropped), stringResource(R.string.img_http_sms_logo),
                    Modifier.size(32.dp))
                Text(stringResource(R.string.app_name), style = MaterialTheme.typography.headlineSmall)
            }
            NavigationDrawerItem({ Text(stringResource(R.string.messages)) }, true, close,
                Modifier.padding(horizontal = 12.dp), icon = { Icon(Icons.Outlined.ChatBubbleOutline, null) })
            NavigationDrawerItem({ Text(stringResource(R.string.cloud)) }, false, { close(); onCloud() },
                Modifier.padding(horizontal = 12.dp), icon = { Icon(Icons.Outlined.Cloud, null) })
            if (!contacts) {
                Spacer(Modifier.weight(1f))
                TextButton({ close(); onContacts() }, Modifier.padding(16.dp)) {
                    Text(stringResource(R.string.show_contacts))
                }
            }
        }
    }) {
        Box(Modifier.fillMaxSize().safeDrawingPadding()) {
            Column {
                Row(Modifier.fillMaxWidth().heightIn(min = 64.dp).padding(horizontal = 6.dp),
                    verticalAlignment = Alignment.CenterVertically) {
                    IconButton({ scope.launch { drawer.open() } }) {
                        Icon(Icons.Default.Menu, stringResource(R.string.open_menu))
                    }
                    Text(stringResource(R.string.messages), Modifier.weight(1f), fontSize = 22.sp)
                    if (!connected) IconButton(onCloud) {
                        Icon(Icons.Outlined.CloudOff, stringResource(R.string.connect_cloud))
                    }
                }
                if (reconnect && !connected) {
                    TextButton(onCloud, Modifier.padding(horizontal = 12.dp)) {
                        Text(stringResource(R.string.cloud_paused))
                    }
                }
                if (offerAlerts) {
                    Row(Modifier.fillMaxWidth().padding(horizontal = 12.dp), verticalAlignment = Alignment.CenterVertically) {
                        TextButton(onAlerts, Modifier.weight(1f)) {
                            Icon(Icons.Outlined.Notifications, null)
                            Spacer(Modifier.width(8.dp))
                            Text(stringResource(R.string.enable_alerts))
                        }
                        IconButton(dismiss) { Icon(Icons.Default.Close, stringResource(R.string.dismiss)) }
                    }
                }
                val page = history.page
                if (page.rows.isEmpty()) {
                    HistoryPlaceholder(history, R.string.empty_inbox)
                } else {
                    LazyColumn(contentPadding = PaddingValues(bottom = 104.dp)) {
                        items(page.rows, key = { it.threadId }) { row ->
                            Preview(row, page.names[row.address].orEmpty()) { open(row.threadId) }
                        }
                        if (page.rows.size >= history.limit) item { More(history) }
                    }
                }
            }
            ExtendedFloatingActionButton(
                text = { Text(stringResource(R.string.new_message)) },
                icon = { Icon(Icons.Outlined.ChatBubbleOutline, null) },
                onClick = { open(null) },
                modifier = Modifier.align(Alignment.BottomEnd).padding(18.dp)
            )
        }
    }
}

@Composable
internal fun More(history: Window) {
    Box(Modifier.fillMaxWidth(), contentAlignment = Alignment.Center) {
        if (history.page.loading) CircularProgressIndicator(Modifier.size(24.dp))
        else TextButton(history::more) { Text(stringResource(R.string.load_older)) }
    }
}

@Composable
internal fun HistoryPlaceholder(history: Window, emptyLabel: Int) {
    Column(Modifier.fillMaxSize().padding(24.dp), horizontalAlignment = Alignment.CenterHorizontally,
        verticalArrangement = Arrangement.Center) {
        when {
            history.page.failed -> {
                Text(stringResource(R.string.history_error))
                TextButton({ history.revision++ }) { Text(stringResource(R.string.retry)) }
            }
            history.page.loading -> CircularProgressIndicator()
            else -> Text(stringResource(emptyLabel), color = MaterialTheme.colorScheme.onSurfaceVariant)
        }
    }
}

@Composable
internal fun CloudBadge(message: LocalMessage) {
    message.badgeLabel()?.let {
        Icon(Icons.Outlined.Cloud, stringResource(it), Modifier.size(16.dp), tint = MaterialTheme.colorScheme.primary)
    }
}

@Composable
internal fun messageTime(date: Long) = DateFormat.getTimeFormat(LocalContext.current).format(Date(date))

@Composable
internal fun LocalMessage.title(name: String) = when {
    group -> stringResource(R.string.group_message)
    name.isBlank() -> stringResource(R.string.unknown_sender)
    else -> name
}

@Composable
private fun Preview(row: LocalMessage, name: String, onClick: () -> Unit) {
    val colors = MaterialTheme.colorScheme
    val unread = stringResource(R.string.unread)
    val title = row.title(name)
    val weight = if (row.read) FontWeight.Normal else FontWeight.SemiBold
    Row(Modifier.fillMaxWidth().clickable(onClick = onClick).padding(horizontal = 16.dp, vertical = 13.dp),
        horizontalArrangement = Arrangement.spacedBy(12.dp), verticalAlignment = Alignment.CenterVertically) {
        val backgrounds = listOf(0xFFDFEDFA, 0xFFFBE7D8, 0xFFE1F1E9, 0xFFF4E5F3)
        val letter = title.firstOrNull()?.takeIf { it.isLetter() }?.uppercase() ?: "#"
        val background = when {
            isSystemInDarkTheme() -> colors.secondaryContainer
            letter == "#" -> Color(0xFFECEDEF)
            else -> Color(backgrounds[name.hashCode().mod(backgrounds.size)])
        }
        Box(Modifier.size(42.dp).background(background, CircleShape), contentAlignment = Alignment.Center) {
            Text(letter, color = colors.onSecondaryContainer)
        }
        Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(3.dp)) {
            Row(horizontalArrangement = Arrangement.spacedBy(6.dp), verticalAlignment = Alignment.CenterVertically) {
                Text(title, Modifier.weight(1f), maxLines = 1, overflow = TextOverflow.Ellipsis,
                    fontSize = 16.sp, fontWeight = weight)
                val time = if (DateUtils.isToday(row.date)) messageTime(row.date)
                    else DateUtils.formatDateTime(LocalContext.current, row.date, DateUtils.FORMAT_SHOW_DATE or DateUtils.FORMAT_ABBREV_MONTH)
                Text(time, color = if (row.read) colors.onSurfaceVariant else colors.primary, fontSize = 12.sp)
            }
            Row(horizontalArrangement = Arrangement.spacedBy(5.dp), verticalAlignment = Alignment.CenterVertically) {
                CloudBadge(row)
                val content = row.text.ifBlank { stringResource(R.string.picture) }
                val preview = when {
                    !row.outgoing -> content
                    row.failed -> stringResource(R.string.failed_preview, content)
                    row.sendUnconfirmed() -> stringResource(R.string.unconfirmed_preview, content)
                    row.pending -> stringResource(R.string.pending_preview, content)
                    else -> stringResource(R.string.you_preview, content)
                }
                Text(preview, Modifier.weight(1f), color = if (row.read) colors.onSurfaceVariant else colors.onSurface,
                    fontSize = 14.sp, fontWeight = weight, maxLines = 1, overflow = TextOverflow.Ellipsis)
                if (!row.read) Spacer(Modifier.size(8.dp).background(colors.primary, CircleShape)
                    .semantics { contentDescription = unread })
            }
        }
    }
}
