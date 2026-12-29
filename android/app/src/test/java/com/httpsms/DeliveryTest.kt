package com.httpsms

import org.junit.Assert.*
import org.junit.Test
import java.io.File
import javax.xml.parsers.DocumentBuilderFactory

class DeliveryTest {
    @Test fun roleLossPausesWorkAndRecoveryUsesSavedFileInsteadOfRedownloading() {
        assertEquals(DownloadStep.PAUSE, downloadStep(false, false, "start"))
        assertEquals(DownloadStep.PAUSE, downloadStep(false, true, "complete"))
        assertEquals(DownloadStep.STORE, downloadStep(true, true, "timeout"))
        assertEquals(DownloadStep.DOWNLOAD, downloadStep(true, false, "start"))
        assertEquals(DownloadStep.FAIL, downloadStep(true, false, "timeout"))
    }

    @Test fun missingSimNeverDefaultsToFirstOfTwoOrSubstitutesForExplicitSlot() {
        assertEquals(-1, receivingSubscription(-1, -1, mapOf(0 to 5, 1 to 7)))
        assertEquals(-1, receivingSubscription(-1, 0, mapOf(1 to 7)))
        assertEquals(7, receivingSubscription(-1, -1, mapOf(1 to 7)))
        assertEquals(5, receivingSubscription(5, 1, mapOf(1 to 7)))
    }

    @Test fun malformedCarrierResponseCanBeRefetchedButInlinePduIsNotDiscarded() {
        assertTrue(discardResponse(false, "https://carrier.example/mms/1"))
        assertFalse(discardResponse(true, "https://carrier.example/mms/1"))
        assertFalse(discardResponse(false, ""))
    }

    @Test fun roleLossVisibleThreadAndDeniedNotificationsSuppressAlert() {
        assertTrue(shouldAlert(7, 8, true, true))
        assertFalse(shouldAlert(7, 7, true, true))
        assertFalse(shouldAlert(7, null, false, true))
        assertFalse(shouldAlert(7, null, true, false))
    }

    @Test fun lateCallbackCannotOverwriteRetriedOrReplacedMessage() {
        val request = Download(7, "row", "attempt", "login", 123)
        assertTrue(request.matches("attempt", "row"))
        assertFalse(request.matches("old", "row"))
        assertFalse(request.matches("attempt", "other"))
        assertFalse(request.matches("attempt", null))
    }

    @Test fun repeatedCarrierNotificationUsesSubscriptionAndTransactionNotChangingHeaders() {
        val first = notificationReceipt(7, "tx", "https://mmsc.example/1", byteArrayOf(1))
        assertEquals(first, notificationReceipt(7, "tx", "https://mmsc.example/1", byteArrayOf(2)))
        assertNotEquals(first, notificationReceipt(8, "tx", "https://mmsc.example/1", byteArrayOf(1)))
        assertNotEquals(first, notificationReceipt(7, "tx", "https://mmsc.example/2", byteArrayOf(1)))
        assertNotEquals(notificationReceipt(7, "", "", byteArrayOf(1)),
            notificationReceipt(7, "", "", byteArrayOf(2)))
    }

    @Test fun onlySuccessfulBoundedCarrierFilesAreParsed() {
        assertFalse(acceptDownload(false, 100))
        assertFalse(acceptDownload(true, 0))
        assertFalse(acceptDownload(true, Long.MAX_VALUE))
        assertTrue(acceptDownload(true, 3_000_000))
    }

    @Test fun observerReplayAfterLoginCannotForwardAnUnauthorizedDelivery() {
        val receipts = mutableSetOf<String>()
        val forwarded = mutableListOf<ForwardTicket>()
        val login = ForwardTicket("new", 5, true)
        for (mms in listOf(false, true)) {
            val digest = receipt(mms, 5, listOf(byteArrayOf(1, 2)))
            for (ticket in listOf(null, login)) {
                routeDelivery(digest, true, ticket, receipts::add, { forwarded.add(it) }, { fail("observer wrote locally") })
            }
        }
        assertEquals(2, receipts.size)
        assertTrue(forwarded.isEmpty())
        routeDelivery("new delivery", true, login, receipts::add, { forwarded.add(it) }, { fail() })
        assertEquals(listOf(login), forwarded)
    }

    @Test fun failedSchedulingKeepsOriginalDownloadAndReplayCannotInsertAnotherRow() {
        val receipts = mutableSetOf<String>()
        val rows = mutableListOf<Download>()
        val scheduled = mutableListOf<Download>()
        fun deliver(ticket: ForwardTicket?) {
            routeDelivery("same", false, ticket, receipts::add, { fail() }) { session ->
                val request = Download(7, "row", "attempt", session, 123)
                assertFalse(scheduleDownload(request, { rows.add(it) }, {
                    assertEquals(request, rows.single())
                    error("scheduler unavailable")
                }, { fail() }))
            }
        }
        deliver(null)
        deliver(ForwardTicket("new", 5, false))
        assertEquals(1, rows.size)
        assertNull(rows.single().session)
        val outstanding = rows.toMutableList()
        assertTrue(scheduleDownload(outstanding.single(), null, { scheduled.add(it) }, { outstanding.remove(it) }))
        assertTrue(outstanding.isEmpty())
        assertEquals(rows, scheduled)
    }

    @Test fun mixedTransportPreviewsOnlyRequestOnePerThreadAndTransport() {
        val calls = mutableListOf<Pair<Long, Boolean>>()
        val page = threadPreviews(linkedMapOf(1L to true, 2L to false, 3L to true), 2) { id, mms, limit ->
            calls += id to mms
            assertEquals(1, limit)
            if (mms != (id == 1L)) emptyList() else listOf(
                LocalMessage(id, mms, id, "a", "", id, false, true, 5, false, false, false, emptyList())
            )
        }
        assertEquals(listOf(2L, 1L), page.map { it.threadId })
        assertFalse(page.first().read)
        assertEquals(listOf(1L to false, 1L to true, 2L to false, 2L to true), calls)
    }

    @Test fun threadReadUpdateExcludesPendingMmsButIncludesFinalFailures() {
        assertFalse(readSelection(false).contains("m_type"))
        assertTrue(readSelection(true).contains("(m_type != 130 OR st = 135)"))
    }

    @Test fun multipartReplayOnlyInsertsOnceAndPreservesPartBoundaries() {
        val seen = mutableSetOf<String>()
        val rows = mutableListOf<String?>()
        val pdus = listOf(byteArrayOf(1, 2), byteArrayOf(3))
        fun deliver(sub: Int, parts: List<ByteArray>, ticket: ForwardTicket? = null) =
            routeDelivery(receipt(false, sub, parts), false, ticket, seen::add, { fail() }, { rows.add(it) })
        deliver(5, pdus)
        deliver(5, pdus.map { it.clone() }, ForwardTicket("new", 5, false))
        deliver(6, pdus)
        deliver(5, listOf(byteArrayOf(1), byteArrayOf(2, 3)))
        assertEquals(listOf<String?>(null, null, null), rows)
    }

    @Test fun onlyAcknowledgedOriginalRowShowsBadge() {
        assertNotEquals(key(false, 1), key(true, 1))
        val before = Origin("original")
        assertFalse(before.badge("original"))
        assertFalse(before.after(ReceiveResult.CLIENT_ERROR).badge("original"))
        assertFalse(before.after(ReceiveResult.RETRYABLE_ERROR).badge("original"))
        val acknowledged = before.after(ReceiveResult.SUCCESS)
        assertTrue(acknowledged.badge("original"))
        assertFalse(acknowledged.badge("replacement"))
    }

    @Test fun observerCannotFollowRoleChangeOrUseAnotherSubscriptionOrLogin() {
        val observer = ForwardTicket("login", 7, true)
        assertTrue(observer.valid("login", 7, false, false, true))
        assertFalse(observer.valid("login", 7, true, false, true))
        assertFalse(observer.valid("login", 7, false, true, true))
        val local = observer.copy(observer = false)
        assertTrue(local.valid("login", 7, true, true, true))
        assertFalse(local.valid("login", 7, true, false, true))
        assertFalse(local.valid("new", 7, false, true, true))
        assertFalse(local.valid("login", 8, false, true, true))
        assertFalse(local.valid("login", 7, true, true, false))
        assertFalse(local.valid(null, 7, true, true, true))
    }

    @Test fun historicalOrAmbiguousObserverCandidatesStayLocal() {
        val candidate = MmsInboxCandidate(1, "tx", "url", 100, "sender", 7)
        assertTrue(candidate.newDelivery(7, 100_900))
        assertFalse(candidate.copy(dateSeconds = 99).newDelivery(7, 100_900))
        assertFalse(candidate.copy(subscriptionId = null).newDelivery(7, 100_900))
        assertFalse(candidate.newDelivery(8, 100_900))
    }

    @Test fun inboxUnreadIsForWholeThreadButBadgeIsForPreviewOnly() {
        fun sms(id: Long, thread: Long, read: Boolean, cloud: Boolean) =
            LocalMessage(id, false, thread, "a", "b", id * 1000, read, read, 9, cloud, false, false, emptyList())
        val first = sms(1, 5, false, true)
        val latest = sms(3, 5, true, false)
        val other = sms(2, 6, false, true).copy(mms = true)
        val page = conversations(listOf(latest, first, other), 2)
        assertEquals(listOf(latest.copy(read = false), other), page)
        assertEquals(page.take(1), conversations(listOf(latest, first, other), 1))
    }

    @Test fun groupIsNotInferredFromSingleReceivingNumber() {
        assertFalse(groupRecipients(false, listOf("me"), emptyList()))
        assertTrue(groupRecipients(false, listOf("me", "other"), emptyList()))
        assertTrue(groupRecipients(false, listOf("me"), listOf("cc")))
        assertTrue(groupRecipients(true, listOf("one", "two"), emptyList()))
    }

    @Test fun defaultDeliveryRequiresSystemPermissionsAndPrivateCallback() {
        val manifest = DocumentBuilderFactory.newInstance().newDocumentBuilder()
            .parse(File("src/main/AndroidManifest.xml"))
        val receivers = manifest.getElementsByTagName("receiver")
        val entries = (0 until receivers.length).map { receivers.item(it) as org.w3c.dom.Element }
        for ((action, permission) in listOf("SMS_DELIVER" to "BROADCAST_SMS", "WAP_PUSH_DELIVER" to "BROADCAST_WAP_PUSH")) {
            val receiver = entries.singleOrNull {
                it.getElementsByTagName("action").item(0)?.attributes?.getNamedItem("android:name")?.nodeValue ==
                    "android.provider.Telephony.$action"
            }
            assertNotNull(action, receiver)
            assertEquals("android.permission.$permission", receiver!!.getAttribute("android:permission"))
        }
        assertEquals("false", entries.single { it.getAttribute("android:name") == ".IncomingMms" }
            .getAttribute("android:exported"))
    }
}
