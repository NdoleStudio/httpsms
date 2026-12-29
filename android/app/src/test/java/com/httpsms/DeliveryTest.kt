package com.httpsms

import org.junit.Assert.*
import org.junit.Test
import java.io.File
import javax.xml.parsers.DocumentBuilderFactory

private val incoming = LocalMessage(3, true, 4, "123", "", 1000, false, false, 7,
    false, false, false, emptyList())

internal class DeliveryTest {
    private class Receipts : ReceiptBook {
        val entries = mutableMapOf<String, DeliveryReceipt>()
        override fun reserve(digest: String, fresh: DeliveryReceipt) = entries.putIfAbsent(digest, fresh)
        override fun inserted(digest: String) {
            entries[digest] = entries.getValue(digest).copy(needsInsert = false, session = null)
        }
    }

    @Test fun failedForwardHandoffKeepsTheOriginalTicketUntilWorkIsDurable() {
        val pending = mutableListOf<PendingForward>()
        val request = PendingForward(ForwardTicket("first", 9, false), 100, true, 8, "stamp")
        val scheduled = mutableListOf<PendingForward>()
        fun attempt(fail: Boolean) = handoffForward(request, {
            if (fail) error("queue unavailable")
            scheduled.add(it)
        }, { pending.remove(it) })
        pending.add(request)
        attempt(true)
        assertEquals(listOf(request), pending)
        assertTrue(scheduled.isEmpty())
        attempt(false)
        assertTrue(pending.isEmpty())
        assertEquals(listOf(request), scheduled)
    }

    @Test fun privateSpoolReopensOriginalPartsAndConsentWithoutBroadcastRedelivery() {
        val folder = File("build/test-inbound-${java.util.UUID.randomUUID()}")
        try {
            val first = Inbound(false, 9, 123L, null, "3gpp", listOf(byteArrayOf(2, 3), byteArrayOf(4)))
            InboundSpool(folder).stage("sms", first)
            InboundSpool(folder).stage("sms", first.copy(received = 456L, session = "late"))
            val reopened = InboundSpool(folder)
            assertEquals(listOf("sms"), reopened.pending())
            val saved = reopened.read("sms")!!
            assertEquals(123L, saved.received)
            assertNull(saved.session)
            assertEquals(9, saved.sub)
            assertEquals("3gpp", saved.format)
            assertEquals(listOf(listOf<Byte>(2, 3), listOf<Byte>(4)), saved.parts.map { it.toList() })
            reopened.remove("sms")
            assertTrue(folder.listFiles()!!.isEmpty())
        } finally {
            folder.deleteRecursively()
        }
    }

    @Test fun failedProviderInsertCanRetryLocallyButCannotAcquireALaterLogin() {
        for (mms in listOf(false, true)) {
            val digest = receipt(mms, 7, listOf(byteArrayOf(9)))
            val seen = Receipts()
            val inserted = mutableListOf<String?>()
            var attempts = 0
            fun deliver(ticket: ForwardTicket?) {
                routeDelivery(Delivery(digest, false, ticket, if (ticket == null) 10 else 20), seen, { fail() }, { received ->
                    assertEquals(10L, received)
                    if (++attempts == 1) error("provider unavailable")
                    7L
                }) { _, _, session ->
                    inserted.add(session)
                }
            }
            assertThrows(IllegalStateException::class.java) { deliver(null) }
            repeat(2) { deliver(ForwardTicket("later", 7, false)) }
            assertEquals(2, attempts)
            assertEquals(listOf<String?>(null), inserted)
        }
    }

    @Test fun retriedInsertKeepsOnlyTheOriginalStillEligibleSession() {
        val originalSession = "first"
        for (session in listOf(originalSession, "later-login")) {
            val receipts = Receipts()
            val first = ForwardTicket(originalSession, 7, false)
            assertThrows(IllegalStateException::class.java) {
                routeDelivery(Delivery("sms", false, first, 10), receipts, { fail() }, { error("unavailable") }) { _, _, _ -> fail() }
            }
            routeDelivery(Delivery("sms", true, first.copy(observer = true), 15), receipts, { fail("observer replay") },
                { error("observer insert") }) { _, _, _ -> fail() }
            val saved = mutableListOf<String?>()
            routeDelivery(Delivery("sms", false, first.copy(session = session), 20), receipts, { fail() }, { 9L }) { _, _, authorized ->
                saved.add(authorized)
            }
            assertEquals(listOf(originalSession.takeIf { it == session }), saved)
        }
    }

    @Test fun restartAfterProviderInsertRecoversMissingRegistrationWithoutReinserting() {
        val receipts = Receipts()
        var existing: Long? = null
        assertThrows(IllegalStateException::class.java) {
            routeDelivery(Delivery("mms", false, null, 10), receipts, { fail() }, { 1L.also { existing = it } }) {
                _, _, _ -> error("download registration interrupted")
            }
        }
        val recovered = mutableListOf<Long>()
        repeat(2) {
            routeDelivery(Delivery("mms", false, null, 20), receipts, { fail() }, { existing ?: error("duplicate insert") }) {
                id, received, session ->
                assertEquals(10L, received)
                assertNull(session)
                recovered += id
            }
        }
        assertEquals(listOf(1L), recovered)
    }

    @Test fun observerReplayAfterLoginCannotForwardAnUnauthorizedDelivery() {
        val receipts = Receipts()
        val forwarded = mutableListOf<ForwardTicket>()
        val login = ForwardTicket("new", 5, true)
        for (mms in listOf(false, true)) {
            val digest = receipt(mms, 5, listOf(byteArrayOf(1, 2)))
            for (ticket in listOf(null, login)) {
                routeDelivery(Delivery(digest, true, ticket, 10), receipts, { forwarded.add(it) },
                    { error("observer wrote locally") }) { _, _, _ -> fail() }
            }
        }
        assertEquals(2, receipts.entries.size)
        assertTrue(forwarded.isEmpty())
        routeDelivery(Delivery("new delivery", true, login, 20), receipts, { forwarded.add(it) },
            { error("observer wrote locally") }) { _, _, _ -> fail() }
        assertEquals(listOf(login), forwarded)
    }

    @Test fun failedSchedulingKeepsOriginalDownloadAndReplayCannotInsertAnotherRow() {
        val receipts = Receipts()
        val rows = mutableListOf<Download>()
        val scheduled = mutableListOf<Download>()
        fun deliver(ticket: ForwardTicket?) {
            routeDelivery(Delivery("same", false, ticket, 123), receipts, { fail() }, { 7L }) { id, received, session ->
                val request = Download(id, "row", "scheduled-attempt", session, received)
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

    @Test fun multipartReplayOnlyInsertsOnceAndPreservesPartBoundaries() {
        val seen = Receipts()
        val rows = mutableListOf<String?>()
        val pdus = listOf(byteArrayOf(1, 2), byteArrayOf(3))
        fun deliver(sub: Int, parts: List<ByteArray>, ticket: ForwardTicket? = null) =
            routeDelivery(Delivery(receipt(false, sub, parts), false, ticket, 100), seen, { fail() }, { 1L }) { _, _, session ->
                rows.add(session)
            }
        deliver(5, pdus)
        deliver(5, pdus.map { it.clone() }, ForwardTicket("new", 5, false))
        deliver(6, pdus)
        deliver(5, listOf(byteArrayOf(1), byteArrayOf(2, 3)))
        assertEquals(listOf<String?>(null, null, null), rows)
    }
}

internal class MmsDownloadTest {
    @Test fun completionOnlyResumesForTheOriginalCompletedMms() {
        val completedStamp = "complete"
        val token = "initial-attempt"
        val download = Download(1, "pending", token, "account", 25)
        assertFalse(download.completed(completedStamp))
        val completing = download.copy(completion = completedStamp)
        assertTrue(completing.completed(completedStamp))
        assertFalse(completing.completed(null))
        assertFalse(completing.completed("replacement"))
        assertTrue(completing.matches(token, "pending"))
    }

    @Test fun carrierLocationOnlyAppendsTransactionWhenConfiguredAndTrailingEquals() {
        val transaction = "token"
        val url = "https://mmsc.example/m?id="
        assertEquals(url + transaction, downloadLocation(url, transaction, true))
        assertEquals(url, downloadLocation(url, transaction, false))
        assertEquals(url + "old", downloadLocation(url + "old", transaction, true))
        assertNull(responseTarget(false, url))
        assertEquals(url, responseTarget(true, url))
    }

    @Test fun automaticRetrievalAndDeferralRespondToNotificationButManualRetrievalAcknowledgesResponse() {
        val tx = "notification".toByteArray()
        val response = "retrieval".toByteArray()
        assertEquals("notification", carrierReply(tx, response, false, true)!!.transaction.toString(Charsets.UTF_8))
        assertEquals(ReplyType.RETRIEVED, carrierReply(tx, response, false, true)?.type)
        assertEquals(ReplyType.DEFERRED, carrierReply(tx, null, false, false)?.type)
        assertEquals(ReplyType.ACKNOWLEDGE, carrierReply(tx, response, true, true)?.type)
        assertEquals("retrieval", carrierReply(tx, response, true, true)!!.transaction.toString(Charsets.UTF_8))
        assertNull(carrierReply(tx, null, true, false))
        assertNull(carrierReply(null, response, false, true))
    }

    @Test fun roleLossPausesWorkAndRecoveryUsesSavedFileInsteadOfRedownloading() {
        assertEquals(DownloadStep.PAUSE, downloadStep(false, false, "start"))
        assertEquals(DownloadStep.PAUSE, downloadStep(false, true, "complete"))
        assertEquals(DownloadStep.STORE, downloadStep(true, true, "timeout"))
        assertEquals(DownloadStep.DOWNLOAD, downloadStep(true, false, "start"))
        assertEquals(DownloadStep.FAIL, downloadStep(true, false, "timeout"))
    }

    @Test fun malformedCarrierResponseCanBeRefetchedButInlinePduIsNotDiscarded() {
        assertTrue(discardResponse(false, "https://carrier.example/mms/1"))
        assertFalse(discardResponse(true, "https://carrier.example/mms/1"))
        assertFalse(discardResponse(false, ""))
    }

    @Test fun lateCallbackCannotOverwriteRetriedOrReplacedMessage() {
        val currentToken = "attempt"
        val request = Download(7, "row", currentToken, "login", 123)
        assertTrue(request.matches(currentToken, "row"))
        assertFalse(request.matches("old", "row"))
        assertFalse(request.matches(currentToken, "other"))
        assertFalse(request.matches(currentToken, null))
    }

    @Test fun repeatedCarrierNotificationUsesSubscriptionAndTransactionNotChangingHeaders() {
        val location = "https://mmsc.example/1"
        val first = notificationReceipt(7, "tx", location, byteArrayOf(1))
        assertEquals(first, notificationReceipt(7, "tx", location, byteArrayOf(2)))
        assertNotEquals(first, notificationReceipt(8, "tx", location, byteArrayOf(1)))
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
}

internal class MessageAlertTest {
    @Test fun roleLossVisibleThreadAndDeniedNotificationsSuppressAlert() {
        assertTrue(shouldAlert(7, 8, true, true))
        assertFalse(shouldAlert(7, 7, true, true))
        assertFalse(shouldAlert(7, null, false, true))
        assertFalse(shouldAlert(7, null, true, false))
    }

    @Test fun aBurstOfUnreadMessagesUsesOneNotificationPerThread() {
        val tags = (1L..100L).map { alertTag(incoming.copy(id = it, mms = it % 2 == 0L)) }.toSet()
        assertEquals(1, tags.size)
        assertFalse(alertTag(incoming.copy(threadId = 5)) in tags)
    }

    @Test fun recoveredOlderDeliveryCannotReplaceANewerAlertAfterRestart() {
        val book = ThreadAlerts()
        val newer = threadAlert(incoming.copy(id = 2), 200)
        book.restore(newer.tag, newer.token, newer.order) { fail("unexpected eviction") }
        book.publish(threadAlert(incoming, 100), { fail("unexpected cancellation") }) {
            fail("older delivery replaced a newer unread alert")
        }
    }

    @Test fun olderReadOrDelayedPostCannotReplaceOrClearNewerUnreadArrival() {
        val newer = incoming.copy(id = 4, date = 0)
        val book = ThreadAlerts()
        val active = mutableMapOf<String, String>()
        fun post(row: LocalMessage, order: Long) {
            book.publish(threadAlert(row, order), { active.remove(it) }) { active[it.tag] = it.token }
        }
        post(incoming, 1)
        post(newer, 3)
        post(incoming.copy(id = 5), 2)
        assertEquals(mapOf(alertTag(newer) to threadAlert(newer, 3).token), active)
        for (stale in listOf(incoming, newer.copy(mms = false), newer.copy(date = 2000))) {
            book.read(stale) { fail("older acknowledgement canceled the current alert") }
        }
        val restored = ThreadAlerts()
        restored.restore(active.keys.single(), active.values.single()) { fail("unexpected eviction") }
        restored.read(incoming) { fail("stale acknowledgement after process death") }
        restored.read(newer.copy(read = true, cloud = true)) { active.remove(it) }
        assertTrue(active.isEmpty())
    }

    @Test fun manyThreadsEvictLeastRecentlyUpdatedAlertsWithoutTouchingOtherChannels() {
        val retainedTag = "conversation:81"
        val messageChannel = "local.messages"
        val book = ThreadAlerts()
        val active = mutableSetOf<String>()
        fun post(thread: Long, order: Long) {
            book.publish(threadAlert(incoming.copy(threadId = thread, id = order), order),
                { active.remove(it) }) { active.add(it.tag) }
            assertTrue(active.size <= 20)
        }
        for (n in 1L..100L) post(n, n)
        assertEquals((81L..100L).map { "conversation:$it" }.toSet(), active)
        post(81, 101)
        post(101, 102)
        assertTrue(retainedTag in active)
        assertFalse("conversation:82" in active)
        assertTrue(messengerAlert(messageChannel, retainedTag, 0))
        assertTrue(messengerAlert(messageChannel, "conversation:81:mms:12:1000:false", 0))
        assertFalse(messengerAlert(messageChannel, "conversation:other", 0))
        assertFalse(messengerAlert("listener", retainedTag, 0))
        assertFalse(messengerAlert(messageChannel, null, 1))
        assertFalse(messengerAlert(messageChannel, retainedTag, 1))
    }

    @Test fun restoredAlertsKeepTheMostRecentThreadsAndReserveRoomForNewOnes() {
        val book = ThreadAlerts()
        val canceled = mutableListOf<String>()
        for (id in 1L..25L) book.restore("conversation:$id", "row$id") { canceled += it }
        book.publish(threadAlert(incoming.copy(threadId = 26), 1), { canceled += it }) {}
        assertEquals((1..6).map { "conversation:$it" }, canceled)
    }
}

internal class InboxPolicyTest {
    @Test fun draftOnlyThreadsDoNotHideOlderHistory() {
        val read = sequenceOf(1L to true, 2L to true, 3L to false, 4L to true)
        val page = threadPreviews(read, 1) { id, mms, _ ->
            check(id < 4)
            if (id == 3L && !mms) listOf(incoming.copy(threadId = id, read = true)) else emptyList()
        }
        assertEquals(listOf(3L), page.map { it.threadId })
        assertFalse(page.single().read)
    }

    @Test fun missingSimNeverDefaultsToFirstOfTwoOrSubstitutesForExplicitSlot() {
        assertEquals(-1, receivingSubscription(-1, -1, mapOf(0 to 5, 1 to 7)))
        assertEquals(-1, receivingSubscription(-1, 0, mapOf(1 to 7)))
        assertEquals(7, receivingSubscription(-1, -1, mapOf(1 to 7)))
        assertEquals(5, receivingSubscription(5, 1, mapOf(1 to 7)))
    }

    @Test fun mixedTransportPreviewsOnlyRequestOnePerThreadAndTransport() {
        val calls = mutableListOf<Pair<Long, Boolean>>()
        val page = threadPreviews(sequenceOf(1L to true, 2L to false, 3L to true), 2) { id, mms, limit ->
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

    @Test fun onlyAcknowledgedOriginalRowShowsBadge() {
        val stamp = "original"
        assertNotEquals(key(false, 1), key(true, 1))
        val before = Origin(stamp)
        assertFalse(before.badge(stamp))
        assertFalse(before.after(ReceiveResult.CLIENT_ERROR).badge(stamp))
        assertFalse(before.after(ReceiveResult.RETRYABLE_ERROR).badge(stamp))
        val acknowledged = before.after(ReceiveResult.SUCCESS)
        assertTrue(acknowledged.badge(stamp))
        assertFalse(acknowledged.badge("replacement"))
    }

    @Test fun observerCannotFollowRoleChangeOrUseAnotherSubscriptionOrLogin() {
        val session = "login"
        val observer = ForwardTicket(session, 7, true)
        assertTrue(observer.valid(session, 7, false, false, true))
        assertFalse(observer.valid(session, 7, true, false, true))
        assertFalse(observer.valid(session, 7, false, true, true))
        val local = observer.copy(observer = false)
        assertTrue(local.valid(session, 7, true, true, true))
        assertFalse(local.valid(session, 7, true, false, true))
        assertFalse(local.valid("new", 7, false, true, true))
        assertFalse(local.valid(session, 8, false, true, true))
        assertFalse(local.valid(session, 7, true, true, false))
        assertFalse(local.valid(null, 7, true, true, true))
    }

    @Test fun historicalOrAmbiguousObserverCandidatesStayLocal() {
        val candidate = MmsInboxCandidate(1, "tx", "url", 100, "sender", 7)
        assertTrue(candidate.newDelivery(7, 100_900))
        assertFalse(candidate.copy(dateSeconds = 99).newDelivery(7, 100_900))
        assertTrue(candidate.copy(dateSeconds = 99).newDelivery(7, 100_900, 80_000))
        assertFalse(candidate.copy(dateSeconds = 99).newDelivery(7, 100_900, 100_000))
        assertFalse(candidate.copy(dateSeconds = 69).newDelivery(7, 100_900, 10_000))
        assertFalse(candidate.copy(subscriptionId = 8).newDelivery(7, 100_900, 80_000))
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
