package com.httpsms

import com.httpsms.ui.messages.*
import com.httpsms.ui.main.MainUiState
import org.junit.Assert.*
import org.junit.Test
import org.w3c.dom.Element
import java.io.File
import javax.xml.parsers.DocumentBuilderFactory

private const val MESSAGE_BODY = "hello"
private val message = LocalMessage(1, false, 4, "123", MESSAGE_BODY, 100, true, true,
    7, false, false, false, emptyList())

internal class MessagesTest {
    @Test fun externalComposeOnlyProducesAnEditableSingleRecipientDraft() {
        assertEquals("123", recipient("smsto:123?body=hi"))
        assertEquals("+14155550123", recipient("sms:%2B14155550123"))
        assertEquals("+14155550123", recipient("mmsto:+14155550123"))
        assertEquals(Draft("123", "hi & bye"), externalDraft("mms:123?body=hi%20%26%20bye", null))
        assertEquals(Draft("123", "extra"), externalDraft("sms:123?body=hi", "extra"))
    }

    @Test fun ambiguousOrMalformedRecipientsCannotBeSent() {
        val body = "hello"
        for (uri in listOf("smsto:123;456", "sms:123,456", "mms:123%3B456", "mmsto:%ZZ",
            "tel:123", "sms:Bank", "smsto:", "123")) {
            val draft = externalDraft(uri, body)
            assertEquals("", draft.address)
            assertFalse(draft.canSend(3))
        }
        assertFalse(Draft("123", body).canSend(null))
        assertFalse(Draft("123", "  ").canSend(3))
        assertTrue(Draft("123", "hi").canSend(3))
    }

    @Test fun rolePrecedesPermissionsEvenOnDirectAndUnsupportedDevicesNeverPrompt() {
        assertEquals(Setup.Unsupported, setup(false, false, false, true))
        assertEquals(Setup.Unavailable, setup(true, false, false, false))
        assertEquals(Setup.Role, setup(true, false, true, true))
        assertEquals(Setup.Permissions, setup(true, true, false, false))
        assertEquals(Setup.Ready, setup(true, true, true, false))
        assertFalse(Setup.Role.cloudOnly(play = true))
        assertTrue(Setup.Role.cloudOnly(play = false))
        assertTrue(Setup.Unavailable.cloudOnly(play = false))
        assertFalse(Setup.Unsupported.cloudOnly(play = false))
    }

    @Test fun activeThreadSimWinsUnlessTheUserExplicitlySelectedAnother() {
        val active = listOf(3, 7)
        assertEquals(7, sendingSim(active, null, 7, 3))
        assertEquals(3, sendingSim(active, null, 8, 3))
        assertNull(sendingSim(active, null, null, -1))
        assertEquals(3, sendingSim(active, 3, 7, 7))
        assertNull(sendingSim(listOf(7), 3, 7, 7))
    }

    @Test fun replyingRequiresASingleNumericSenderEvenWithAThreadId() {
        assertTrue(listOf(message).canReply())
        assertFalse(listOf(message.copy(group = true), message).canReply())
        assertFalse(listOf(message.copy(address = "Bank")).canReply())
        assertFalse(emptyList<LocalMessage>().canReply())
    }

    @Test fun providerRefreshCannotRetargetATypedReply() {
        val draft = Draft("123", "private", selected = 7)
        assertNull(listOf(message.copy(address = "456")).replyDraft(draft))
        assertEquals(draft, listOf(message.copy(address = "1-23")).replyDraft(draft))
        assertEquals("456", listOf(message.copy(address = "456")).replyDraft(Draft())?.address)
    }

    @Test fun cloudDashboardKeepsPhysicalSlotWhenOnlySecondSimIsRegistered() {
        assertEquals(2, MainUiState(phoneNumberSIM2 = "222", isDualSim = false).firstSlot)
        assertEquals(1, MainUiState(phoneNumberSIM2 = "222", isDualSim = true).firstSlot)
        assertEquals(1, MainUiState(phoneNumberSIM1 = "111").firstSlot)
    }

    @Test fun contactLookupIsOptionalAndFailuresFallBackToSender() {
        assertEquals("Maya", senderName("123", true) { "Maya" })
        assertEquals("123", senderName("123", true) { throw SecurityException() })
        assertEquals("123", senderName("123", false) { fail(); null })
        assertEquals("Bank", senderName("Bank", true) { fail(); null })
    }

    @Test fun cloudOriginDoesNotImplyASuccessfulSendAndIsIndependentOfLogin() {
        val api = message.copy(cloud = true)
        assertNull(message.badgeLabel())
        assertEquals(R.string.sent_via_api, api.badgeLabel())
        assertEquals(R.string.api_origin, api.copy(pending = true).badgeLabel())
        assertEquals(R.string.api_origin, api.copy(failed = true).badgeLabel())
        assertEquals(R.string.forwarded_to_cloud, api.copy(outgoing = false).badgeLabel())
    }

    @Test fun retryRequiresTheFailedPhoneSendOrDownloadTicketNotJustAMissingBadge() {
        val failed = message.copy(failed = true, retryable = true)
        assertEquals(Draft("123", MESSAGE_BODY, selected = 7), failed.retryDraft())
        assertNull(failed.copy(retryable = false).retryDraft())
        assertNull(failed.copy(cloud = true).retryDraft())
        assertNull(failed.copy(pending = true).retryDraft())
        assertNull(failed.copy(group = true).retryDraft())
        assertNull(failed.copy(address = "Bank").retryDraft())
        val download = failed.copy(outgoing = false, mms = true)
        assertNull(download.retryDraft())
        assertTrue(download.canDownloadAgain())
        assertFalse(download.copy(retryable = false).canDownloadAgain())
    }
}

internal class EditorNavigationTest {
    @Test fun notificationAndLauncherNavigationKeepTheOriginalEditorAndItsDraft() {
        val model = MessagesViewModel()
        model.access(Setup.Ready)
        model.open(4)
        val original = model.editor!!
        original.draft = Draft("123", "unsent", selected = 7)
        model.open(8)
        assertEquals(Draft(), model.editor!!.draft)
        model.inbox()
        model.open(4)
        assertSame(original, model.editor)
        assertEquals("unsent", model.editor!!.draft.text)
        model.open(4)
        assertSame(original, model.editor)
        model.open(8)
        model.access(Setup.Role)
        model.access(Setup.Ready)
        model.open(4)
        assertEquals(Draft(), model.editor!!.draft)
    }

    @Test fun sendToCannotReplaceAnUnsentNewMessageWithoutConfirmation() {
        val originalText = "first"
        val model = MessagesViewModel()
        model.access(Setup.Ready)
        model.open(null, Draft("123", originalText))
        val original = model.editor!!
        model.open(null, externalDraft("sms:456?body=next", null))
        assertSame(original, model.editor)
        assertEquals(originalText, model.editor!!.draft.text)
        model.resolveReplacement(false)
        assertSame(original, model.editor)
        model.inbox()
        model.open(null, Draft("456", "next"))
        assertNull(model.editor)
        assertNotNull(model.pendingDraft)
        model.resolveReplacement(true)
        assertEquals(Draft("456", "next"), model.editor!!.draft)
        assertNull(model.pendingDraft)
        model.open(null, Draft("789", "other"))
        model.access(Setup.Role)
        assertNull(model.pendingDraft)
        model.access(Setup.Ready)
        model.open(null)
        assertEquals(Draft(), model.editor!!.draft)
    }

    @Test fun completedBackgroundSendDoesNotLeaveADuplicateDraft() {
        val model = MessagesViewModel()
        model.access(Setup.Ready)
        model.open(null, Draft("123", "first"))
        val sending = model.editor!!
        model.open(8)
        model.sent(sending, 4)
        assertEquals(8L, model.editor!!.thread)
        model.open(null)
        assertEquals(Draft(), model.editor!!.draft)
    }

    @Test fun staleSendCompletionCannotReplaceNewDraftOrReopenAfterRoleLoss() {
        val model = MessagesViewModel()
        model.access(Setup.Ready)
        model.open(1)
        val old = model.editor!!
        model.open(null, Draft("123", "new"))
        model.sent(old, 1)
        assertEquals("new", model.editor!!.draft.text)
        val current = model.editor!!
        model.access(Setup.Permissions)
        model.sent(current, 2)
        assertNull(model.editor)
    }

    @Test fun launcherIsTheDefaultHandlerForAllComposeSchemesNotTheCloudDashboard() {
        val manifest = DocumentBuilderFactory.newInstance().newDocumentBuilder()
            .parse(File("src/main/AndroidManifest.xml"))
        fun Element.elements(tag: String) = getElementsByTagName(tag).let { nodes ->
            (0 until nodes.length).map { nodes.item(it) as Element }
        }
        fun Element.has(tag: String, value: String) =
            elements(tag).any { it.getAttribute("android:name") == value }
        val launcher = manifest.documentElement.elements("activity").single {
            it.has("category", "android.intent.category.LAUNCHER")
        }
        assertEquals(".MessagesActivity", launcher.getAttribute("android:name"))
        assertEquals("true", launcher.getAttribute("android:exported"))
        val compose = launcher.elements("intent-filter").single {
            it.has("action", "android.intent.action.SENDTO")
        }
        assertTrue(compose.has("category", "android.intent.category.DEFAULT"))
        assertEquals(setOf("sms", "smsto", "mms", "mmsto"),
            compose.elements("data").map { it.getAttribute("android:scheme") }.toSet())
    }
}

internal class MessageViewportTest {
    private val smsKey = "sms:1"
    private val mmsKey = "mms:1"

    @Test fun openingAThreadDoesNotSuppressAlertsBeforeLatestRowIsLaidOut() {
        val model = MessagesViewModel()
        model.open(4)
        assertNull(model.visibleThread)
        model.access(Setup.Ready)
        model.resumed = true
        assertNull(model.visibleThread)
        model.open(8)
        assertNull(model.visibleThread)
        model.resumed = false
        assertNull(model.visibleThread)
        model.resumed = true
        model.access(Setup.Role)
        assertNull(model.editor)
        assertNull(model.visibleThread)
        model.access(Setup.Ready)
        assertNull(model.visibleThread)
    }

    @Test fun scrollingAwayOrShowingStaleRowsDoesNotAcknowledgeOrSuppressANewMessage() {
        val model = MessagesViewModel()
        model.access(Setup.Ready)
        model.resumed = true
        model.open(4)
        val newer = message.copy(mms = true, outgoing = false, read = false)
        assertEquals(4L, model.viewport(message, smsKey))
        assertFalse(shouldAlert(4, MessageAlerts.visibleThread, true, true))
        assertNull(model.viewport(message, null))
        assertTrue(shouldAlert(4, MessageAlerts.visibleThread, true, true))
        assertNull(model.viewport(newer, smsKey))
        assertTrue(shouldAlert(4, MessageAlerts.visibleThread, true, true))
        assertEquals(4L, model.viewport(newer, mmsKey))
        assertFalse(shouldAlert(4, MessageAlerts.visibleThread, true, true))
        model.open(8)
        assertNull(MessageAlerts.visibleThread)
        assertNull(model.viewport(newer, mmsKey))
        model.open(4)
        model.resumed = false
        assertNull(model.viewport(newer, mmsKey))
        assertNull(MessageAlerts.visibleThread)
    }

    @Test fun anEarlierLayoutCannotAcknowledgeANewArrivalOrCompletedDownload() {
        val model = MessagesViewModel()
        model.access(Setup.Ready)
        model.resumed = true
        model.open(4)
        val incoming = message.copy(outgoing = false, read = false)
        model.viewport(incoming, smsKey)
        assertTrue(MessageAlerts.showing(incoming))
        assertFalse(MessageAlerts.showing(incoming.copy(id = 2)))
        val mms = incoming.copy(mms = true)
        assertFalse(MessageAlerts.showing(mms))
        model.viewport(mms.copy(pending = true), mmsKey)
        assertFalse(MessageAlerts.showing(mms))
        model.viewport(mms, mmsKey)
        assertTrue(MessageAlerts.showing(mms))
        model.access(Setup.Role)
        assertFalse(MessageAlerts.showing(mms))
    }

    @Test fun backdatedPictureMustHaveItsOwnLayoutBeforeAcknowledgement() {
        val textKey = "sms:8"
        val sms = message.copy(id = 8, date = 1456, outgoing = false, read = false)
        val picture = sms.copy(mms = true, id = 3, date = 1000)
        val late = picture.copy(id = 8, date = 0)
        val rows = listOf(sms, picture, late)
        val model = MessagesViewModel()
        model.access(Setup.Ready)
        model.resumed = true
        model.open(4)
        model.viewport(sms, textKey, laidOutRows(rows, mapOf(0 to textKey, 1 to "mms:3")))
        assertTrue(MessageAlerts.showing(picture))
        assertFalse(MessageAlerts.showing(late))
        model.viewport(sms, null, laidOutRows(rows, mapOf(2 to "mms:8")))
        assertTrue(MessageAlerts.showing(late))
        assertFalse(MessageAlerts.showing(sms))
        assertNull(MessageAlerts.visibleThread)
        model.inbox()
        assertEquals(emptyList<LocalMessage>(), laidOutRows(rows, mapOf(2 to textKey)))
        assertArrayEquals(arrayOf("4", "8", "1456"), readArguments(sms))
        assertArrayEquals(arrayOf("4", "3", "1"), readArguments(picture))
        assertArrayEquals(arrayOf("4", "8", "0"), readArguments(late))
    }
}
