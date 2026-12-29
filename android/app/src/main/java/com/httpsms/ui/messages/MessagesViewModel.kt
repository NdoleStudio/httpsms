package com.httpsms.ui.messages

import android.content.Context
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.httpsms.IncomingMms
import com.httpsms.LocalMessage
import com.httpsms.MessageSender
import com.httpsms.R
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
    val visibleThread get() = editor?.thread.takeIf { resumed && setup == Setup.Ready }

    fun access(next: Setup) {
        if (setup == Setup.Ready && next != Setup.Ready) inbox()
        setup = next
    }

    fun inbox() {
        editor = null
    }

    fun open(thread: Long?, initial: Draft = Draft()) {
        editor = Editor(thread, initial)
    }

    fun sent(source: Editor, thread: Long) {
        if (editor !== source || setup != Setup.Ready) return
        if (source.thread != thread) open(thread) else source.draft = Draft()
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
