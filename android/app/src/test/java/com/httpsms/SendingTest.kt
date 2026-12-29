package com.httpsms

import org.junit.Assert.*
import org.junit.Test
import org.w3c.dom.Element
import java.io.File
import javax.xml.parsers.DocumentBuilderFactory

internal class SendingTest {
    @Test fun interruptedPreparationMatchesOnlyTheReservedOutgoingRow() {
        val attempt = OutboxPreparation(100, 7, outgoingStamp(7, "123", "one"))
        assertTrue(attempt.matches(100, 7, "123", "one"))
        assertFalse(attempt.matches(101, 7, "123", "one"))
        assertFalse(attempt.matches(100, 8, "123", "one"))
        assertFalse(attempt.matches(100, 7, "321", "one"))
        assertFalse(attempt.matches(100, 7, "123", "two"))
        val record = SendRecord("id", false, null, SendProgress.start(1))
        assertFalse(record.interruptedBeforeHandoff())
        assertTrue(record.copy(preparation = attempt).interruptedBeforeHandoff())
        assertFalse(record.copy(preparation = attempt,
            progress = record.progress.record(0, false, true, 101)).interruptedBeforeHandoff())
    }

    @Test fun defaultSendsPersistOnceBeforeDispatchAndDirectGatewaySkipsProvider() {
        val carrierCall = "dispatch"
        for (local in listOf(true, false)) {
            val calls = mutableListOf<String>()
            val reserved = mutableSetOf<String>()
            repeat(2) {
                dispatchSend(local, { true }, { reserved.add("request") }, {
                    calls += "insert"
                    15L
                }, { calls += carrierCall })
            }
            assertEquals(if (local) listOf("insert", carrierCall) else listOf(carrierCall), calls)
        }
    }

    @Test fun authorizationLostDuringOutboxInsertionPreventsCarrierCall() {
        var valid = true
        assertThrows(IllegalStateException::class.java) {
            dispatchSend(true, { valid }, { true }, {
                valid = false
                11L
            }, { fail("sent with stale authorization") })
        }
    }

    @Test fun sessionLostWhileStagingMediaCannotCreateARowForTheNextAccount() {
        var active = true
        var inserted = false
        assertThrows(IllegalStateException::class.java) {
            dispatchSend(true, { active }, { active = false; true }, {
                inserted = true
                11L
            }, { fail("sent with stale authorization") })
        }
        assertFalse(inserted)
    }

    @Test fun quickReplyDoesNotGuessOrReplaceASelectedSim() {
        val both = listOf(9, 12)
        assertNull(outgoingSubscription(both, null, -1))
        assertNull(outgoingSubscription(both, 7, 12))
        assertNull(outgoingSubscription(both, -1, 12))
        assertNull(outgoingSubscription(emptyList(), null, 9))
        assertEquals(9, outgoingSubscription(both, 9, 12))
        assertEquals(12, outgoingSubscription(both, null, 12))
        assertEquals(9, outgoingSubscription(listOf(9), null, -1))
        assertNull(destination("123,456"))
        assertNull(destination("Bank123"))
        assertEquals("123", destination("123"))
        assertEquals("+18005550100", destination("+1 (800) 555-0100"))
    }

    @Test fun encryptedMmsKeepsAllApiAttachmentsAndDecryptsOnlyTheCaption() {
        val caption = Encrypter.encrypt("secret", "Meet here")
        val urls = listOf("https://example.org/photo.jpg?token=abc", "https://example.org/audio.mp3")
        val mms = apiContent(caption, true, "secret", urls) { url ->
            if (url == urls.first()) "image/jpeg" to byteArrayOf(3) else "audio/mpeg" to byteArrayOf(5)
        }
        assertEquals("Meet here", mms.text)
        assertEquals(listOf("image/jpeg", "audio/mpeg"), mms.media.map { it.type })
        assertEquals(listOf("0_photo.jpg", "1_audio.mp3"), mms.media.map { it.name })
        assertArrayEquals(byteArrayOf(5), mms.media.last().data)
        assertThrows(IllegalArgumentException::class.java) {
            apiContent(caption, true, null, urls) { error("must reject before download") }
        }
    }

    @Test fun pictureScalingHonorsBothCarrierAxesWithoutEnlargement() {
        assertEquals(640 to 480, pictureDimensions(4000, 3000, 800, 480))
        assertEquals(320 to 640, pictureDimensions(2000, 4000, 320, 900))
        assertEquals(100 to 100, pictureDimensions(100, 100, 320, 480))
    }

    @Test fun quickResponseRequiresAndroidPermissionAndCarrierCallbackIsPrivate() {
        val document = DocumentBuilderFactory.newInstance().newDocumentBuilder()
            .parse(File("src/main/AndroidManifest.xml"))
        fun component(type: String, name: String): Element {
            val nodes = document.getElementsByTagName(type)
            val match = (0 until nodes.length).map { nodes.item(it) as Element }
                .singleOrNull { it.getAttribute("android:name") == name }
            assertNotNull(name, match)
            return match!!
        }
        val service = component("service", ".QuickReplyService")
        assertEquals("true", service.getAttribute("android:exported"))
        assertEquals("android.permission.SEND_RESPOND_VIA_MESSAGE", service.getAttribute("android:permission"))
        val filter = service.getElementsByTagName("intent-filter").item(0) as Element
        assertEquals("android.intent.action.RESPOND_VIA_MESSAGE",
            (filter.getElementsByTagName("action").item(0) as Element).getAttribute("android:name"))
        val schemes = filter.getElementsByTagName("data")
        assertEquals(setOf("sms", "smsto", "mms", "mmsto"),
            (0 until schemes.length).map { (schemes.item(it) as Element).getAttribute("android:scheme") }.toSet())
        assertEquals("false", component("receiver", ".SendResultReceiver").getAttribute("android:exported"))
    }
}

internal class CarrierResultTest {
    private val failedEvent = "FAILED"

    @Test fun missingCallbackTimesOutWithoutProducingFailureOrLosingLateSuccess() {
        val row = LocalMessage(1, false, 2, "", "", 1000, true, true, 9, false, false, true, emptyList())
        assertFalse(row.unconfirmedAt(1_800_999))
        assertTrue(row.unconfirmedAt(1_801_000))
        assertFalse(row.copy(outgoing = false).unconfirmedAt(1_801_000))
        assertFalse(row.copy(pending = false).unconfirmedAt(1_801_000))
        val progress = SendProgress.start(2).record(0, false, true, 9000)
        assertTrue(progress.events().isEmpty())
        assertEquals(listOf(SendEvent("SENT", 1_900_000)), progress.record(1, false, true, 1_900_000).events())
    }

    @Test fun carrierMmsResponseMustMatchAttemptAndConfirmSuccess() {
        val transaction = "attempt"
        fun confirmation(status: Int) = byteArrayOf(0x8c.toByte(), 0x81.toByte(), 0x98.toByte()) +
            transaction.toByteArray() + byteArrayOf(0, 0x8d.toByte(), 0x92.toByte(), 0x92.toByte(), status.toByte())
        assertTrue(mmsAccepted(transaction, null))
        assertTrue(mmsAccepted(transaction, confirmation(0x80)))
        assertFalse(mmsAccepted(transaction, confirmation(0x81)))
        assertFalse(mmsAccepted("old", confirmation(0x80)))
        assertFalse(mmsAccepted(transaction, byteArrayOf(0)))
    }

    @Test fun localMmsCompletesWithoutCloudOrDeliveryReportAndStaleRowIsNotUpdated() {
        val rowStamp = "first"
        val pending = SendRecord("token", true, null, SendProgress.start(1), 99L, rowStamp)
        val sent = pending.copy(progress = pending.progress.record(0, false, true, 12))
        assertNull(sent.nextEvent())
        assertNull(sent.providerBox("replacement"))
        assertNull(pending.providerBox(rowStamp))
        assertEquals(2, sent.providerBox(rowStamp))
        val failed = pending.copy(progress = pending.progress.record(0, false, false, 13))
        assertEquals(5, failed.providerBox(rowStamp))
        val cloud = failed.copy(ticket = SendTicket("session", "id", "SIM1", 8))
        assertEquals(failedEvent, cloud.nextEvent()?.name)
        assertNull(cloud.copy(reported = 1).nextEvent())
    }

    @Test fun lastPartSuccessCannotHideAnEarlierFailure() {
        assertFalse(allSent(listOf(true, false, true)))
        val first = SendProgress.start(3).record(2, false, true, 10)
        assertTrue(first.events().isEmpty())
        assertEquals(first, first.record(2, false, true, 11))
        val failed = first.record(1, false, false, 12, "NO_SERVICE")
        assertEquals(listOf(SendEvent(failedEvent, 12, "NO_SERVICE")), failed.events())
        assertEquals(failed, failed.record(0, false, true, 13).record(1, false, true, 14))
    }

    @Test fun deliveryBeforeSendSurvivesReloadAndReportsInOrder() {
        val early = SendProgress.start(2).record(1, true, true, 1)
            .record(1, false, true, 2).record(0, true, true, 3)
        assertTrue(early.events().isEmpty())
        val restored = SendProgress(early.sent, early.delivery, early.sentAt, early.deliveryAt, early.reason)
        val complete = restored.record(0, false, true, 4)
        assertEquals(listOf(SendEvent("SENT", 4), SendEvent("DELIVERED", 4)), complete.events())
        assertEquals(complete, complete.record(1, true, false, 5))
        assertEquals(complete, complete.record(10, false, false, 6))
    }

    @Test fun failedDeliveryIsNotASendFailureOrALocalRetry() {
        val sent = SendProgress.start(1).record(0, false, true, 5)
        val rejected = sent.record(0, true, false, 6)
        assertTrue(rejected.sentSuccessfully)
        assertEquals(listOf(SendEvent("SENT", 5), SendEvent(failedEvent, 6, "CANNOT BE DELIVERED")),
            rejected.events())
        assertNull(deliverySuccess(true, 0x20, "3gpp"))
        assertEquals(false, deliverySuccess(true, 0x40, "3gpp"))
        assertEquals(true, deliverySuccess(true, 0, "3gpp"))
    }

    @Test fun unconfirmedForwardingIsNotDelivery() {
        assertNull(deliverySuccess(true, 1, "3gpp"))
        assertNull(deliverySuccess(true, null, "3gpp"))
        assertNull(deliverySuccess(true, 0, null))
        assertNull(deliverySuccess(true, 0, "unknown-format"))
        assertEquals(false, deliverySuccess(false, 0, "3gpp"))
    }

    @Test fun cdmaAcceptanceAndTemporaryErrorsAreNotDelivery() {
        val cdma = "3gpp2"
        assertNull(deliverySuccess(true, 0, cdma))
        assertNull(deliverySuccess(true, 0x00010000, cdma))
        assertNull(deliverySuccess(true, 0x02040000, cdma))
        assertEquals(true, deliverySuccess(true, 0x00020000, cdma))
        assertEquals(false, deliverySuccess(true, 0x00030000, cdma))
        assertEquals(false, deliverySuccess(true, 0x03050000, cdma))
        assertEquals(false, deliverySuccess(false, 0x00020000, cdma))
    }
}

internal class CloudReportingTest {
    @Test fun onlyTransientOutstandingFailuresTriggerWorkerRetry() {
        for (status in listOf(408, 429, 500, 503)) {
            assertThrows(java.io.IOException::class.java) { outstandingResponse(status) { error("unexpected body") } }
        }
        for (status in listOf(401, 403, 404, 410, 422)) {
            assertNull(outstandingResponse(status) { error("unexpected body") })
        }
        assertEquals("payload", outstandingResponse(200) { "payload" })
    }

    private val deliveredEvent = "DELIVERED"

    @Test fun missingMappingPausesReportsWithoutConsumingTheirAcknowledgement() {
        val session = "current"
        val ticket = SendTicket(session, "id", "SIM2", 9, 200)
        val record = SendRecord("token", false, ticket, SendProgress.start(1).record(0, false, true, 210))
        assertEquals(ReportAccess.PAUSED, ticket.access(session, null, 9, true, 100))
        assertEquals(ReportAccess.REVOKED, ticket.access("other", null, 9, true, 100))
        assertEquals(ReportAccess.REVOKED, ticket.access(session, session, 9, true, 300))
        assertEquals(ReportAccess.REVOKED, ticket.access(session, session, 8, true, 100))
        assertEquals(ReportAccess.REVOKED, ticket.access(session, session, 9, false, 100))
        assertEquals(ReportAccess.READY, ticket.access(session, session, 9, true, 100))
        assertEquals("SENT", record.nextEvent()?.name)
    }

    @Test fun statusRetriesResumeAfterLastAcknowledgedEventButNeverAfterLogout() {
        val progress = SendProgress.start(1).record(0, false, true, 20).record(0, true, true, 30)
        val record = SendRecord("attempt", false, SendTicket("session", "id", "SIM1", 7), progress)
        val requests = mutableListOf<String>()
        var acknowledged = 0
        assertFalse(record.report({ true }, { requests += it.name; it.name == "SENT" }, { acknowledged = it }))
        assertEquals(1, acknowledged)
        val resumed = record.copy(reported = acknowledged)
        assertTrue(resumed.report({ true }, { requests += it.name; true }, { acknowledged = it }))
        assertEquals(2, acknowledged)
        assertEquals(listOf("SENT", deliveredEvent, deliveredEvent), requests)
        assertTrue(resumed.report({ false }, { error("stale event") }, { fail() }))
        assertTrue(record.copy(ticket = null).report({ true }, { error("local event") }, { fail() }))
    }

    @Test fun onlyTheSameEnabledSimAtReceiptCanFetchAndSend() {
        val session = "login"
        val push = SendPush(session, 1001, 9, -1)
        assertFalse(push.eligible(session, 1000, null, 7))
        assertFalse(push.eligible(session, 1000, 6, 7))
        assertFalse(push.eligible("other", 1000, 9, 7))
        assertFalse(push.eligible(session, 1002, 9, 7))
        assertTrue(push.eligible(session, 1000, 9, 7))
        assertNull(push.ticket("id", "SIM2", 7))
        assertNull(push.ticket("id", "SIM1", 7))
        assertNull(push.ticket("id", "DEFAULT", 9))
        assertEquals(SendTicket(session, "id", "SIM1", 9, 1001), push.ticket("id", "SIM1", 9))
    }

    @Test fun scheduledRequestsCanOutliveTheLocalCallbackWindowWithoutLosingTheirReservation() {
        val day = 86_400_000L
        val start = 1L
        assertTrue(freshRequest("1970-01-02T00:00:00Z", start))
        assertTrue(freshPush(17 * day, start))
        val current = SessionStamp("verified", start)
        val removed = mutableListOf<String?>()
        pruneSends(17 * day, current) { cutoff, protected ->
            val rows = listOf(2 * day to "verified", 2 * day to "old", 2 * day to null, 16 * day to null)
            for ((created, session) in rows) if (created < cutoff && session != protected) removed += session
        }
        assertEquals(listOf("old", null), removed)
    }

    @Test fun lateDirectAndDefaultReportsRequeueAfterProcessDeathWithoutReplayingAcknowledgedEvents() {
        val session = "login"
        val ticket = SendTicket(session, "id", "SIM2", 9)
        val sent = SendProgress.start(1).record(0, false, true, 1)
        val late = sent.record(0, true, true, 3_600_000)
        val direct = SendRecord("direct", false, ticket, late, reported = 1)
        val stored = direct.copy(token = "default", row = 42, stamp = "stamp", applied = 2)
        val records = listOf(direct, stored, direct.copy(token = "local", ticket = null),
            direct.copy(token = "reported", reported = 2), direct.copy(token = "waiting", progress = sent),
            direct.copy(token = "old", ticket = ticket.copy(session = "previous")),
            direct.copy(token = "disabled", ticket = ticket.copy(sub = 7)))
        val queued = mutableListOf<String>()
        recoverReports(session, records, { it.valid(session, 9, true) }) {
            queued += "${it.token}:${it.nextEvent()?.name}"
        }
        assertEquals(listOf("direct:DELIVERED", "default:DELIVERED"), queued)
    }

    @Test fun stalePushOrRequestCannotUseNewLoginEvenForSameAccount() {
        val session = "original"
        assertFalse(freshPush(999, 1000))
        assertFalse(freshPush(0, 0))
        assertFalse(freshRequest("1970-01-01T00:00:00.999999999Z", 1000))
        assertFalse(freshRequest("", 1000))
        assertTrue(freshRequest("1970-01-01T03:00:01.000001+03:00", 1000))
        val cloud = SendTicket(session, "api-id", "SIM2", 9)
        assertTrue(cloud.valid(session, 9, true))
        assertFalse(cloud.valid("new", 9, true))
        assertFalse(cloud.valid(null, 9, true))
        assertFalse(cloud.valid(session, 12, true))
        assertFalse(cloud.valid(session, 9, false))
    }
}
