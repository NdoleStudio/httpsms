package com.httpsms.ui.messages

import android.content.Context
import android.database.ContentObserver
import android.net.Uri
import android.os.Build
import android.os.Handler
import android.os.Looper
import android.provider.ContactsContract.PhoneLookup
import android.provider.Telephony
import android.telephony.SubscriptionManager
import androidx.compose.runtime.*
import androidx.compose.ui.platform.LocalContext
import com.httpsms.LocalMessage
import com.httpsms.MessageAlerts
import com.httpsms.MessageStore
import com.httpsms.SmsAccess
import com.httpsms.localAccess
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.conflate
import kotlinx.coroutines.withContext

internal const val PAGE_SIZE = 32

internal data class History(
    val rows: List<LocalMessage> = emptyList(),
    val names: Map<String, String> = emptyMap(),
    val loading: Boolean = true,
    val failed: Boolean = false
)

private fun Context.lookup(address: String) = contentResolver.query(
    Uri.withAppendedPath(PhoneLookup.CONTENT_FILTER_URI, Uri.encode(address)),
    arrayOf(PhoneLookup.DISPLAY_NAME), null, null, null
)?.use { if (it.moveToFirst()) it.getString(0) else null }

internal class Window {
    var page by mutableStateOf(History())
    var limit by mutableIntStateOf(PAGE_SIZE)
    var revision by mutableIntStateOf(0)

    fun more() {
        page = page.copy(loading = true)
        limit += PAGE_SIZE
    }
}

@Composable
internal fun rememberHistory(
    model: MessagesViewModel, thread: Long?, contacts: Boolean, onAccessChanged: () -> Unit
): Window {
    val context = LocalContext.current.applicationContext
    val window = remember(thread, contacts) { Window() }
    if (!model.resumed) return window

    DisposableEffect(window) {
        val observer = object : ContentObserver(Handler(Looper.getMainLooper())) {
            override fun onChange(selfChange: Boolean) { window.revision++ }
        }
        val resolver = context.contentResolver
        runCatching {
            for (uri in listOf(Telephony.Sms.CONTENT_URI, Telephony.Mms.CONTENT_URI, Telephony.MmsSms.CONTENT_URI)) {
                resolver.registerContentObserver(uri, true, observer)
            }
        }
        onDispose {
            resolver.unregisterContentObserver(observer)
            MessageAlerts.visibleThread = null
        }
    }
    LaunchedEffect(window) {
        var first = true
        snapshotFlow { window.limit to window.revision }.conflate().collect { (limit, _) ->
            val result = withContext(Dispatchers.IO) {
                runCatching {
                    val rows = if (thread == null) MessageStore.threads(context, limit)
                        else MessageStore.messages(context, thread, limit)
                    val names = rows.map { it.address }.distinct().associateWith { address ->
                        senderName(address, contacts) { context.lookup(address) }
                    }
                    History(rows, names, loading = false)
                }.getOrElse { History(loading = false, failed = true) }
            }
            if (!context.localAccess()) {
                onAccessChanged()
                return@collect
            }
            window.page = result
            if (thread != null && model.visibleThread == thread && !result.failed && result.rows.isNotEmpty()) {
                MessageAlerts.visibleThread = thread
                if (first || result.rows.any { !it.read && !it.pending }) {
                    first = false
                    withContext(Dispatchers.IO) {
                        runCatching {
                            if (MessageAlerts.visibleThread == thread) MessageStore.markRead(context, thread)
                        }
                    }
                }
            } else MessageAlerts.visibleThread = null
        }
    }
    return window
}

internal data class Sims(val slots: Map<Int, Int> = emptyMap(), val preferred: Int = -1)

@Suppress("DEPRECATION")
@Composable
internal fun rememberSims(resumed: Boolean): Sims {
    val context = LocalContext.current
    var sims by remember { mutableStateOf(Sims()) }
    if (resumed) DisposableEffect(context) {
        val manager = context.getSystemService(SubscriptionManager::class.java)
        val listener = object : SubscriptionManager.OnSubscriptionsChangedListener() {
            override fun onSubscriptionsChanged() {
                sims = Sims(SmsAccess.subscriptions(context).orEmpty(), SubscriptionManager.getDefaultSmsSubscriptionId())
            }
        }
        listener.onSubscriptionsChanged()
        runCatching {
            if (Build.VERSION.SDK_INT >= 30) manager.addOnSubscriptionsChangedListener(context.mainExecutor, listener)
            else manager.addOnSubscriptionsChangedListener(listener)
        }
        onDispose { runCatching { manager.removeOnSubscriptionsChangedListener(listener) } }
    }
    return sims
}
