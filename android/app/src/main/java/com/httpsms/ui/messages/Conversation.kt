package com.httpsms.ui.messages

import android.graphics.ImageDecoder
import android.net.Uri
import android.text.format.DateUtils
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.PickVisualMediaRequest
import androidx.activity.result.contract.ActivityResultContracts.PickVisualMedia
import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowBack
import androidx.compose.material.icons.automirrored.filled.Send
import androidx.compose.material.icons.filled.Close
import androidx.compose.material.icons.outlined.Image
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.ImageBitmap
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.compose.ui.window.Dialog
import com.httpsms.LocalMessage
import com.httpsms.MessageStore
import com.httpsms.R
import com.httpsms.destination
import com.httpsms.key as messageKey
import com.httpsms.localAccess
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import java.time.Instant
import java.time.ZoneId

@Composable
internal fun Conversation(model: MessagesViewModel, editor: Editor, history: Window?) {
    val context = LocalContext.current.applicationContext
    val rows = history?.page?.rows.orEmpty()
    val latest = rows.lastOrNull()
    val draft = if (history == null) editor.draft else rows.replyDraft(editor.draft)
    var expanded by remember { mutableStateOf<Uri?>(null) }
    var replace by remember { mutableStateOf<Draft?>(null) }
    val sims = rememberSims(model.resumed)
    val sim = sendingSim(sims.slots.values, draft?.selected, latest?.subscriptionId, sims.preferred)
    Column(Modifier.fillMaxSize().safeDrawingPadding().imePadding()) {
        ConversationHeader(editor, history, latest, model::inbox)
        Box(Modifier.weight(1f)) {
            if (history != null) {
                if (rows.isEmpty()) HistoryPlaceholder(history, R.string.empty_conversation)
                else Timeline(model, history, TimelineState(
                    obscured = expanded != null || replace != null || model.pendingDraft != null,
                    enabled = !editor.busy, canReply = draft != null
                ), { expanded = it }) { row ->
                    if (row.canDownloadAgain()) model.retryDownload(context, editor, row)
                    else row.retryDraft()?.let {
                        if (editor.draft.text.isNotEmpty() || editor.draft.picture != null) replace = it else editor.draft = it
                    }
                }
            }
        }
        if (draft != null) {
            val selection = SimSelection(sims, sim)
            val hint = editor.error ?: selection.hint(draft)
            if (hint != null) Text(stringResource(hint), Modifier.padding(horizontal = 20.dp),
                color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
            Composer(editor, draft, selection, { expanded = it }) {
                if (sim != null) model.send(context, editor, draft, sim)
            }
        } else if (latest != null) {
            Text(stringResource(if (rows.any { it.group }) R.string.group_read_only else R.string.read_only),
                Modifier.padding(20.dp), color = MaterialTheme.colorScheme.onSurfaceVariant)
        }
    }
    expanded?.let { uri ->
        Dialog({ expanded = null }) {
            Box {
                Picture(uri, Modifier.fillMaxWidth().heightIn(max = 560.dp), large = true)
                FilledTonalIconButton({ expanded = null }, Modifier.align(Alignment.TopEnd)) {
                    Icon(Icons.Default.Close, stringResource(R.string.dismiss))
                }
            }
        }
    }
    replace?.let { retry ->
        AlertDialog(onDismissRequest = { replace = null }, title = { Text(stringResource(R.string.replace_draft)) },
            confirmButton = {
                TextButton({ editor.draft = retry; replace = null }) { Text(stringResource(R.string.replace)) }
            },
            dismissButton = { TextButton({ replace = null }) { Text(stringResource(android.R.string.cancel)) } })
    }
}

@Composable
private fun ConversationHeader(editor: Editor, history: Window?, latest: LocalMessage?, back: () -> Unit) {
    Row(Modifier.fillMaxWidth().heightIn(min = 64.dp).padding(start = 6.dp, end = 16.dp),
        verticalAlignment = Alignment.CenterVertically) {
        IconButton(back) {
            Icon(Icons.AutoMirrored.Filled.ArrowBack, stringResource(R.string.back_to_inbox))
        }
        if (history == null) {
            editor.Field(editor.draft.address, R.string.recipient, Modifier.weight(1f), phone = true) {
                editor.draft = editor.draft.copy(address = it)
            }
        } else if (latest != null) {
            val name = history.page.names[latest.address].orEmpty()
            Column {
                Text(latest.title(name), fontSize = 20.sp, maxLines = 1, overflow = TextOverflow.Ellipsis)
                if (!latest.group && name != latest.address) {
                    Text(latest.address, style = MaterialTheme.typography.bodySmall)
                }
            }
        }
    }
}

private fun LocalMessage.day() = Instant.ofEpochMilli(date).atZone(ZoneId.systemDefault()).toLocalDate()

internal fun laidOutRows(rows: List<LocalMessage>, visible: Map<Int, Any>): List<LocalMessage> =
    visible.mapNotNull { (index, key) ->
        rows.getOrNull(index)?.takeIf { messageKey(it.mms, it.id) == key }
    }

private data class TimelineState(val obscured: Boolean, val enabled: Boolean, val canReply: Boolean)

@Composable
private fun Timeline(
    model: MessagesViewModel, history: Window, state: TimelineState,
    show: (Uri) -> Unit, retry: (LocalMessage) -> Unit
) {
    val context = LocalContext.current.applicationContext
    val page = history.page
    val rows = page.rows.asReversed()
    val list = rememberLazyListState()
    val latest = rows.first()
    val latestKey = messageKey(latest.mms, latest.id)
    var previousKey by remember { mutableStateOf<String?>(null) }
    LaunchedEffect(latestKey) {
        val anchor = list.layoutInfo.visibleItemsInfo.firstOrNull { it.index == list.firstVisibleItemIndex }
        val followLatest = latest.outgoing || (anchor?.key == previousKey && list.firstVisibleItemScrollOffset == 0)
        if (previousKey != null && !list.isScrollInProgress && followLatest) {
            list.scrollToItem(0)
        }
        previousKey = latestKey
    }
    val layout by remember(list) {
        derivedStateOf {
            if (list.isScrollInProgress) emptyMap()
            else list.layoutInfo.visibleItemsInfo.filter {
                it.size > 0 && (it.index != 0 || !list.canScrollBackward)
            }.associate { it.index to it.key }
        }
    }
    val displayed = if (model.resumed && !state.obscured) laidOutRows(rows, layout) else emptyList()
    DisposableEffect(latest, displayed) {
        model.viewport(latest, latestKey.takeIf { latest in displayed }, displayed)
        onDispose { model.viewport(null, null) }
    }
    LaunchedEffect(displayed) {
        if (displayed.any { !it.read && !it.pending }) {
            withContext(Dispatchers.IO) {
                runCatching { MessageStore.markRead(context, displayed) }
            }
        }
    }
    LazyColumn(Modifier.fillMaxSize(), state = list, reverseLayout = true,
        contentPadding = PaddingValues(horizontal = 16.dp, vertical = 8.dp)) {
        itemsIndexed(rows, key = { _, row -> messageKey(row.mms, row.id) }) { index, row ->
            if (row.day() != rows.getOrNull(index + 1)?.day()) {
                val label = if (DateUtils.isToday(row.date)) stringResource(R.string.today)
                    else DateUtils.formatDateTime(LocalContext.current, row.date, DateUtils.FORMAT_SHOW_DATE)
                Box(Modifier.fillMaxWidth().padding(vertical = 14.dp), contentAlignment = Alignment.Center) {
                    Text(label, fontSize = 12.sp, color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
            }
            val canRetry = row.canDownloadAgain() || (state.canReply && row.retryDraft() != null &&
                destination(latest.address) == destination(row.address))
            val retryAction: (() -> Unit)? = if (canRetry) ({ retry(row) }) else null
            Bubble(row, page.names[row.address].orEmpty(), show, state.enabled, retryAction)
        }
        if (rows.size >= history.limit) item { More(history) }
    }
}

@Composable
private fun Bubble(
    row: LocalMessage, name: String, show: (Uri) -> Unit, enabled: Boolean, retry: (() -> Unit)?
) {
    val mine = row.outgoing
    val colors = MaterialTheme.colorScheme
    val shape = if (mine) RoundedCornerShape(18.dp, 18.dp, 4.dp, 18.dp)
        else RoundedCornerShape(18.dp, 18.dp, 18.dp, 4.dp)
    Column(Modifier.fillMaxWidth().padding(bottom = 10.dp),
        horizontalAlignment = if (mine) Alignment.End else Alignment.Start) {
        if (row.group && !mine && name.isNotBlank()) {
            Text(name, Modifier.padding(horizontal = 6.dp), style = MaterialTheme.typography.labelMedium)
        }
        Box(Modifier.fillMaxWidth(.86f), contentAlignment = if (mine) Alignment.CenterEnd else Alignment.CenterStart) {
            Surface(shape = shape, color = if (mine) colors.primary else colors.surfaceContainer,
                contentColor = if (mine) colors.onPrimary else colors.onSurface) {
                Column(Modifier.padding(horizontal = 14.dp, vertical = 10.dp),
                    verticalArrangement = Arrangement.spacedBy(6.dp)) {
                    row.pictures.forEach { uri ->
                        Picture(uri, Modifier.width(190.dp).height(128.dp).clip(RoundedCornerShape(12.dp))
                            .clickable { show(uri) })
                    }
                    if (row.text.isNotEmpty()) Text(row.text, fontSize = 15.sp, lineHeight = 21.sp)
                }
            }
        }
        Row(Modifier.padding(horizontal = 4.dp, vertical = 3.dp),
            horizontalArrangement = Arrangement.spacedBy(5.dp), verticalAlignment = Alignment.CenterVertically) {
            CloudBadge(row)
            val time = messageTime(row.date)
            val status = when {
                !mine -> time
                row.failed -> stringResource(R.string.failed_at, time)
                row.sendUnconfirmed() -> stringResource(R.string.unconfirmed_at, time)
                row.pending -> stringResource(R.string.sending_at, time)
                else -> stringResource(R.string.sent_at, time)
            }
            Text(status, color = if (row.failed) colors.error else colors.onSurfaceVariant, fontSize = 12.sp)
            if (retry != null) TextButton(retry, enabled = enabled) { Text(stringResource(R.string.retry)) }
        }
    }
}

private data class SimSelection(val sims: Sims, val selected: Int?) {
    fun hint(draft: Draft) = when {
        draft.address.isNotBlank() && destination(draft.address) == null -> R.string.invalid_recipient
        sims.slots.isEmpty() -> R.string.no_sim
        selected == null && draft.selected != null -> R.string.sim_gone
        selected == null -> R.string.choose_sim
        else -> null
    }
}

@Composable
private fun Composer(editor: Editor, draft: Draft, selection: SimSelection, show: (Uri) -> Unit, send: () -> Unit) {
    val (sims, sim) = selection
    // AndroidX falls back to ACTION_OPEN_DOCUMENT when the system photo picker is unavailable.
    val picker = rememberLauncherForActivityResult(PickVisualMedia()) { uri ->
        if (uri != null && uri.scheme == "content") {
            editor.draft = draft.copy(picture = uri, selected = draft.selected ?: sim)
        }
    }
    draft.picture?.let { uri ->
        Row(Modifier.padding(start = 20.dp), verticalAlignment = Alignment.CenterVertically) {
            Picture(uri, Modifier.size(92.dp, 60.dp).clip(RoundedCornerShape(12.dp)).clickable { show(uri) })
            IconButton({ editor.draft = draft.copy(picture = null) }, enabled = !editor.busy) {
                Icon(Icons.Default.Close, stringResource(R.string.remove_picture))
            }
        }
    }
    Row(Modifier.fillMaxWidth().padding(start = 4.dp, end = 12.dp, top = 8.dp, bottom = 10.dp),
        horizontalArrangement = Arrangement.spacedBy(4.dp), verticalAlignment = Alignment.CenterVertically) {
        IconButton({
            runCatching { picker.launch(PickVisualMediaRequest(PickVisualMedia.ImageOnly)) }
                .onFailure { editor.error = R.string.picture_unavailable }
        }, enabled = !editor.busy) { Icon(Icons.Outlined.Image, stringResource(R.string.attach_picture)) }
        Row(Modifier.weight(1f).background(MaterialTheme.colorScheme.surfaceContainer, RoundedCornerShape(24.dp))
            .padding(start = 14.dp), verticalAlignment = Alignment.CenterVertically) {
            editor.Field(draft.text, if (draft.picture == null) R.string.text_message else R.string.caption,
                Modifier.weight(1f).padding(vertical = 10.dp)) {
                editor.error = null
                editor.draft = draft.copy(text = it, selected = draft.selected ?: sim)
            }
            var menu by remember { mutableStateOf(false) }
            val slot = sims.slots.entries.firstOrNull { it.value == sim }?.key
            Box {
                TextButton({ menu = true }, enabled = !editor.busy && sims.slots.isNotEmpty(),
                    contentPadding = PaddingValues(horizontal = 8.dp)) {
                    Text(if (slot == null) stringResource(R.string.sim) else stringResource(R.string.sim_slot, slot + 1),
                        fontSize = 12.sp)
                }
                DropdownMenu(expanded = menu, onDismissRequest = { menu = false }) {
                    sims.slots.forEach { (index, id) ->
                        DropdownMenuItem(text = { Text(stringResource(R.string.sim_slot, index + 1)) }, onClick = {
                            menu = false
                            editor.error = null
                            editor.draft = draft.copy(selected = id)
                        })
                    }
                }
            }
        }
        FilledIconButton(send, Modifier.size(48.dp), enabled = !editor.busy && draft.canSend(sim), shape = CircleShape) {
            if (editor.busy) CircularProgressIndicator(Modifier.size(20.dp), strokeWidth = 2.dp)
            else Icon(Icons.AutoMirrored.Filled.Send, stringResource(R.string.send_message))
        }
    }
}

@Composable
private fun Editor.Field(
    value: String, hint: Int, modifier: Modifier, phone: Boolean = false, change: (String) -> Unit
) {
    val label = stringResource(hint)
    val colors = MaterialTheme.colorScheme
    BasicTextField(value, change, modifier.semantics { contentDescription = label }, enabled = !busy,
        textStyle = MaterialTheme.typography.bodyLarge.copy(color = colors.onSurface),
        cursorBrush = SolidColor(colors.primary), singleLine = phone, maxLines = if (phone) 1 else 5,
        keyboardOptions = if (phone) KeyboardOptions(keyboardType = KeyboardType.Phone) else KeyboardOptions.Default,
        decorationBox = { inner ->
            Box {
                if (value.isEmpty()) Text(label, color = colors.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
                inner()
            }
        })
}

@Composable
private fun Picture(uri: Uri, modifier: Modifier, large: Boolean = false) = key(uri) {
    val context = LocalContext.current.applicationContext
    val limit = if (large) 1600 else 480
    var failed by remember(uri) { mutableStateOf(false) }
    val image by produceState<ImageBitmap?>(null, uri, limit) {
        value = withContext(Dispatchers.IO) {
            runCatching {
                check(context.localAccess())
                ImageDecoder.decodeBitmap(ImageDecoder.createSource(context.contentResolver, uri)) { decoder, info, _ ->
                    val size = maxOf(info.size.width, info.size.height)
                    if (size > limit) decoder.setTargetSampleSize(1 + (size - 1) / limit)
                }.asImageBitmap()
            }.getOrNull()
        }
        failed = value == null
    }
    val bitmap = image
    if (bitmap != null) Image(bitmap, stringResource(R.string.picture), modifier,
        contentScale = if (large) ContentScale.Fit else ContentScale.Crop)
    else Box(modifier, contentAlignment = Alignment.Center) {
        if (failed) Text(stringResource(R.string.picture_unavailable), fontSize = 12.sp)
        else CircularProgressIndicator(Modifier.size(20.dp), strokeWidth = 2.dp)
    }
}
