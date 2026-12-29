package com.httpsms.ui.messages

import android.content.Context
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.httpsms.IncomingMms
import com.httpsms.LocalMessage
import com.httpsms.MessageAlerts
import com.httpsms.MessageSender
import com.httpsms.R
import com.httpsms.key
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext

internal class Editor(val thread: Long?, initial: Draft) {
    var draft by mutableStateOf(initial)
    var busy by mutableStateOf(false)
    var error by mutableStateOf<Int?>(null)
}

/** Retain drafts over rotation, but never persist message contents in saved state. */
internal class MessagesViewModel : ViewModel() {
    var setup by mutableStateOf<Setup?>(null)
        private set
    var resumed by mutableStateOf(false)
    var editor by mutableStateOf<Editor?>(null)
        private set
    private val drafts = mutableMapOf<Long?, Editor>()
    var pendingDraft by mutableStateOf<Draft?>(null)
        private set
    var visit by mutableIntStateOf(0)
        private set
    val visibleThread get() = MessageAlerts.visibleThread?.takeIf {
        resumed && setup == Setup.Ready && editor?.thread == it && pendingDraft == null
    }

    fun viewport(latest: LocalMessage?, visibleKey: Any?, displayed: List<LocalMessage> = emptyList()): Long? {
        if (!resumed || setup != Setup.Ready || pendingDraft != null || latest == null ||
            editor?.thread != latest.threadId) {
            MessageAlerts.display(null)
            return null
        }
        val tail = latest.takeIf { visibleKey == key(it.mms, it.id) }
        val otherRows = displayed.filter { it.threadId == latest.threadId && it !== latest }
        MessageAlerts.display(tail, otherRows + listOfNotNull(tail))
        return visibleThread
    }

    fun access(next: Setup) {
        if (setup == Setup.Ready && next != Setup.Ready) {
            MessageAlerts.display(null)
            editor = null
            drafts.clear()
            pendingDraft = null
        }
        setup = next
    }

    fun inbox() {
        MessageAlerts.display(null)
        pendingDraft = null
        editor?.let { if (it.draft != Draft() || it.busy) drafts[it.thread] = it }
        editor = null
    }

    fun open(thread: Long?, initial: Draft? = null) {
        val current = editor
        val existing = current?.takeIf { it.thread == thread } ?: drafts[thread]
        if (initial != null && existing != null && existing.draft != Draft()) {
            MessageAlerts.display(null)
            pendingDraft = initial
            return
        }
        inbox()
        visit++
        editor = drafts.remove(thread) ?: Editor(thread, initial ?: Draft())
    }

    fun resolveReplacement(replace: Boolean) {
        val draft = pendingDraft ?: return
        pendingDraft = null
        if (!replace) return
        inbox()
        drafts.remove(null)
        editor = Editor(null, draft)
    }

    fun sent(source: Editor, thread: Long) {
        drafts.remove(source.thread, source)
        if (editor !== source || setup != Setup.Ready) return
        source.draft = Draft()
        if (source.thread != thread) {
            editor = null
            open(thread)
        }
    }

    fun send(context: Context, source: Editor, draft: Draft, sim: Int) {
        if (!draft.canSend(sim)) return
        submit(source) {
            val thread = withContext(Dispatchers.IO) {
                MessageSender.send(context, draft.address, draft.text, draft.picture, sim)
            }
            check(thread > 0)
            sent(source, thread)
        }
    }

    fun retryDownload(context: Context, source: Editor, row: LocalMessage) {
        if (!row.canDownloadAgain() || row.threadId != source.thread) return
        submit(source) {
            withContext(Dispatchers.IO) { IncomingMms.retry(context, row.id) }
        }
    }

    private fun submit(source: Editor, action: suspend () -> Unit) {
        if (!resumed || setup != Setup.Ready || source !== editor || source.busy) return
        source.busy = true
        source.error = null
        viewModelScope.launch {
            try {
                action()
            } catch (_: Exception) {
                source.error = R.string.message_error
            } finally {
                source.busy = false
            }
        }
    }
}
