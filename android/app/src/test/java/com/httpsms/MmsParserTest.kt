package com.httpsms

import com.google.android.mms.pdu_alt.CharacterSets
import com.google.android.mms.pdu_alt.PduHeaders
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.ByteArrayOutputStream

class MmsParserTest {

    @Test
    fun parsePushData_parsesNotificationIndPdu() {
        val pduBytes = buildNotificationIndBytes(
            transactionId = "T123456789",
            from = "+15551234567/TYPE=PLMN",
            contentLocation = "http://mms.carrier.example/msg/98765"
        )

        val parsed = MmsParser.parsePushData(pduBytes)

        assertTrue("Expected Notification PDU, got $parsed", parsed is ParsedMmsPdu.Notification)
        val notification = parsed as ParsedMmsPdu.Notification
        assertEquals("+15551234567", notification.from)
        assertEquals("T123456789", notification.transactionId)
        assertEquals("http://mms.carrier.example/msg/98765", notification.contentLocation)
    }

    @Test
    fun parsePushData_clearsInsertAddressTokenFromNotificationInd() {
        val pduBytes = buildNotificationIndBytes(
            transactionId = "T999",
            from = null,
            contentLocation = "http://mms.carrier.example/msg/1"
        )

        val parsed = MmsParser.parsePushData(pduBytes) as ParsedMmsPdu.Notification

        assertEquals("", parsed.from)
        assertEquals("T999", parsed.transactionId)
        assertEquals("http://mms.carrier.example/msg/1", parsed.contentLocation)
    }

    @Test
    fun normalizeContentType_stripsParametersAndMapsAliases() {
        assertEquals("image/jpeg", MmsParser.normalizeContentType("image/jpeg; name=IMG_001.jpg"))
        assertEquals("image/jpeg", MmsParser.normalizeContentType("IMAGE/JPG"))
        assertEquals("image/png", MmsParser.normalizeContentType("image/x-png; charset=binary"))
        assertEquals("text/plain", MmsParser.normalizeContentType("Text/Plain; charset=utf-8"))
        assertEquals("audio/mpeg", MmsParser.normalizeContentType("audio/mp3"))
        assertEquals("audio/amr", MmsParser.normalizeContentType("audio/amr-nb"))
        assertEquals("video/3gpp", MmsParser.normalizeContentType("video/3gp"))
        assertEquals("application/smil", MmsParser.normalizeContentType("application/smil; charset=utf-8"))
    }

    @Test
    fun extractContentAndAttachments_filtersSmilAndExtractsTextAndPicture() {
        val jpegBytes = byteArrayOf(0xFF.toByte(), 0xD8.toByte(), 0xFF.toByte(), 0xD9.toByte())
        val parts = listOf(
            MmsPartInput(
                contentType = "application/smil; charset=utf-8",
                text = "<smil><body/></smil>",
                data = "<smil><body/></smil>".toByteArray(),
                charset = CharacterSets.UTF_8,
                name = "smil.xml",
                fileName = null,
                contentLocation = "smil.xml",
                contentId = "<smil>"
            ),
            MmsPartInput(
                contentType = "text/plain; charset=utf-8",
                text = null,
                data = "Look at this photo".toByteArray(Charsets.UTF_8),
                charset = CharacterSets.ANY_CHARSET, // 0 -> must not throw on "*"
                name = "text_0.txt",
                fileName = null,
                contentLocation = null,
                contentId = null
            ),
            MmsPartInput(
                contentType = "image/jpg; name=pic.jpg",
                text = null,
                data = jpegBytes,
                charset = 0,
                name = "my|photo.jpg",
                fileName = null,
                contentLocation = null,
                contentId = null
            )
        )

        val result = MmsParser.extractContentAndAttachments(parts)

        assertEquals("Look at this photo", result.content)
        assertEquals(1, result.attachments.size)
        assertEquals("image/jpeg", result.attachments[0].contentType)
        assertFalse(result.attachments[0].name.contains("|"))
        assertArrayEquals(jpegBytes, result.attachments[0].data)
    }

    @Test
    fun extractContentAndAttachments_skipsOversizedAndEmptyAttachments() {
        val oversized = ByteArray(Constants.MAX_MMS_ATTACHMENT_SIZE.toInt() + 1) { 1 }
        val valid = byteArrayOf(1, 2, 3, 4)
        val parts = listOf(
            MmsPartInput("image/jpeg", null, ByteArray(0), 0, "empty.jpg", null, null, null),
            MmsPartInput("image/jpeg", null, oversized, 0, "huge.jpg", null, null, null),
            MmsPartInput("image/png", null, valid, 0, "ok.png", null, null, null)
        )

        val result = MmsParser.extractContentAndAttachments(parts)

        assertEquals("", result.content)
        assertEquals(1, result.attachments.size)
        assertEquals("ok.png", result.attachments[0].name)
        assertEquals("image/png", result.attachments[0].contentType)
    }

    @Test
    fun selectMatchingCandidate_matchesByTransactionIdFirst() {
        val candidates = listOf(
            MmsInboxCandidate(id = 10, transactionId = "OLD", contentLocation = null, dateSeconds = 1000, from = "+15551234567", subscriptionId = 1),
            MmsInboxCandidate(id = 11, transactionId = "T123", contentLocation = null, dateSeconds = 1005, from = "+15551234567", subscriptionId = 1)
        )

        val matched = MmsParser.selectMatchingCandidate(
            candidates = candidates,
            transactionId = "T123",
            contentLocation = "http://mms.example/1",
            expectedFrom = "+15551234567",
            expectedSubscriptionId = 1,
            maxExistingMmsId = 11, // even if inserted right before snapshot
            receivedAtMillis = 1005_000L,
            processedIds = emptySet()
        )

        assertNotNull(matched)
        assertEquals(11L, matched!!.id)
    }

    @Test
    fun selectMatchingCandidate_matchesByContentLocationWhenTransactionIdDiffers() {
        val candidates = listOf(
            MmsInboxCandidate(id = 20, transactionId = "CARRIER_NEW_TR", contentLocation = "http://mms.example/abc", dateSeconds = 2000, from = "+15559990000", subscriptionId = 2)
        )

        val matched = MmsParser.selectMatchingCandidate(
            candidates = candidates,
            transactionId = "NOTIF_TR",
            contentLocation = "http://mms.example/abc",
            expectedFrom = "+15559990000",
            expectedSubscriptionId = 2,
            maxExistingMmsId = 19,
            receivedAtMillis = 2000_000L,
            processedIds = emptySet()
        )

        assertNotNull(matched)
        assertEquals(20L, matched!!.id)
    }

    @Test
    fun selectMatchingCandidate_fallsBackToNewerRowMatchingNormalizedSender() {
        val candidates = listOf(
            MmsInboxCandidate(id = 30, transactionId = "OLD_TR", contentLocation = null, dateSeconds = 3000, from = "5551234567", subscriptionId = 1),
            MmsInboxCandidate(id = 31, transactionId = "OTHER_TR", contentLocation = null, dateSeconds = 3010, from = "+15550009999", subscriptionId = 1),
            MmsInboxCandidate(id = 32, transactionId = "RETR_TR", contentLocation = null, dateSeconds = 3011, from = "(555) 123-4567", subscriptionId = 1)
        )

        val matched = MmsParser.selectMatchingCandidate(
            candidates = candidates,
            transactionId = "NOTIF_TR",
            contentLocation = "http://mms.example/xyz",
            expectedFrom = "+15551234567",
            expectedSubscriptionId = 1,
            maxExistingMmsId = 30,
            receivedAtMillis = 3010_000L,
            processedIds = emptySet()
        )

        assertNotNull(matched)
        assertEquals(32L, matched!!.id)
    }

    @Test
    fun selectMatchingCandidate_doesNotMatchOlderRowOrDifferentSender() {
        val candidates = listOf(
            MmsInboxCandidate(id = 30, transactionId = "OLD_TR", contentLocation = null, dateSeconds = 3000, from = "+15551234567", subscriptionId = 1),
            MmsInboxCandidate(id = 31, transactionId = "OTHER_TR", contentLocation = null, dateSeconds = 3010, from = "+15559998888", subscriptionId = 1),
            MmsInboxCandidate(id = 32, transactionId = "BLANK_TR", contentLocation = null, dateSeconds = 3012, from = "", subscriptionId = 1)
        )

        val matched = MmsParser.selectMatchingCandidate(
            candidates = candidates,
            transactionId = "NOTIF_TR",
            contentLocation = "http://mms.example/xyz",
            expectedFrom = "+15551234567",
            expectedSubscriptionId = 1,
            maxExistingMmsId = 30,
            receivedAtMillis = 3010_000L,
            processedIds = emptySet()
        )

        assertNull(matched)
    }

    @Test
    fun selectMatchingCandidate_skipsAlreadyProcessedIds() {
        val candidates = listOf(
            MmsInboxCandidate(id = 40, transactionId = "T40", contentLocation = "http://mms.example/40", dateSeconds = 4000, from = "+15551234567", subscriptionId = 1)
        )

        val matched = MmsParser.selectMatchingCandidate(
            candidates = candidates,
            transactionId = "T40",
            contentLocation = "http://mms.example/40",
            expectedFrom = "+15551234567",
            expectedSubscriptionId = 1,
            maxExistingMmsId = 39,
            receivedAtMillis = 4000_000L,
            processedIds = setOf(40L)
        )

        assertNull(matched)
    }

    @Test
    fun selectMatchingCandidate_filtersBySubscriptionIdAcrossDualSims() {
        val candidates = listOf(
            MmsInboxCandidate(id = 51, transactionId = "SHARED_TR", contentLocation = "http://mms.sim2/1", dateSeconds = 5000, from = "+15551234567", subscriptionId = 2)
        )

        val wrongSim = MmsParser.selectMatchingCandidate(
            candidates = candidates,
            transactionId = "SHARED_TR",
            contentLocation = "http://mms.sim1/1",
            expectedFrom = "+15551234567",
            expectedSubscriptionId = 1,
            maxExistingMmsId = 50,
            receivedAtMillis = 5000_000L,
            processedIds = emptySet()
        )
        assertNull(wrongSim)

        val unsetSubCandidates = listOf(
            MmsInboxCandidate(id = 52, transactionId = "T52", contentLocation = null, dateSeconds = 5005, from = "+15551234567", subscriptionId = -1)
        )
        val matchedSingleSim = MmsParser.selectMatchingCandidate(
            candidates = unsetSubCandidates,
            transactionId = "T52",
            contentLocation = "",
            expectedFrom = "+15551234567",
            expectedSubscriptionId = 1,
            maxExistingMmsId = 50,
            receivedAtMillis = 5005_000L,
            processedIds = emptySet()
        )
        assertNotNull(matchedSingleSim)
        assertEquals(52L, matchedSingleSim!!.id)
    }

    @Test
    fun selectMatchingCandidate_requiresIdentifierMatchWhenExpectedSenderIsUnknown() {
        val candidates = listOf(
            MmsInboxCandidate(id = 61, transactionId = "UNRELATED_TR", contentLocation = "http://mms/other", dateSeconds = 6005, from = "+15559998888", subscriptionId = 1)
        )

        val noIdMatch = MmsParser.selectMatchingCandidate(
            candidates = candidates,
            transactionId = "NOTIF_TR",
            contentLocation = "http://mms/mine",
            expectedFrom = "",
            expectedSubscriptionId = 1,
            maxExistingMmsId = 60,
            receivedAtMillis = 6005_000L,
            processedIds = emptySet()
        )
        assertNull(noIdMatch)

        val exactIdMatch = MmsParser.selectMatchingCandidate(
            candidates = candidates,
            transactionId = "UNRELATED_TR",
            contentLocation = "http://mms/mine",
            expectedFrom = "",
            expectedSubscriptionId = 1,
            maxExistingMmsId = 60,
            receivedAtMillis = 6005_000L,
            processedIds = emptySet()
        )
        assertNotNull(exactIdMatch)
        assertEquals(61L, exactIdMatch!!.id)
    }

    @Test
    fun extractContentAndAttachments_flagsRetryableReadErrorWithoutDroppingMessage() {
        val parts = listOf(
            MmsPartInput("text/plain", "Caption", null, 0, null, null, null, null, readFailed = false),
            MmsPartInput("image/jpeg", null, null, 0, "photo.jpg", null, null, null, readFailed = true)
        )

        val result = MmsParser.extractContentAndAttachments(parts)

        assertTrue(result.hasReadError)
    }

    @Test
    fun buildUniqueWorkName_distinguishesSimSubscriptionAndContentLocation() {
        val sim1 = MmsParser.buildUniqueWorkName("SIM1", 1, "T123", "http://mms.carrier1/1", 100L)
        val sim2 = MmsParser.buildUniqueWorkName("SIM2", 2, "T123", "http://mms.carrier2/1", 100L)
        val sameSimDiffLoc = MmsParser.buildUniqueWorkName("SIM1", 1, "T123", "http://mms.carrier1/2", 100L)
        val sameAll = MmsParser.buildUniqueWorkName("SIM1", 1, "T123", "http://mms.carrier1/1", 999L)

        assertFalse(sim1 == sim2)
        assertFalse(sim1 == sameSimDiffLoc)
        assertEquals(sim1, sameAll)
    }

    @Test
    fun pendingMmsRecord_roundTripsAndPrunesExpiredRecords() {
        val now = 10_000_000L
        val fresh = PendingMmsRecord(
            sim = "SIM1",
            to = "+15550001111",
            from = "+15552223333",
            timestamp = "2026-12-13T12:00:00.000000000Z",
            transactionId = "TR1",
            contentLocation = "http://mms/1",
            subscriptionId = 1,
            maxExistingMmsId = 42L,
            receivedAtMillis = now - 60_000L,
            accountFingerprint = "acct-fp-1"
        )
        val expired = fresh.copy(transactionId = "OLD", receivedAtMillis = now - Constants.PENDING_MMS_TTL_MS - 1L)

        val serialized = PendingMmsRecord.serializeList(listOf(expired, fresh))
        val parsed = PendingMmsRecord.deserializeList(serialized)
        val active = PendingMmsRecord.pruneExpired(parsed, now)

        assertEquals(listOf(fresh), active)
    }

    @Test
    fun classifyReceiveStatusCode_distinguishesSuccessClientErrorAndRetryable() {
        assertEquals(ReceiveResult.SUCCESS, HttpSmsApiService.classifyReceiveStatusCode(200))
        assertEquals(ReceiveResult.SUCCESS, HttpSmsApiService.classifyReceiveStatusCode(201))
        assertEquals(ReceiveResult.CLIENT_ERROR, HttpSmsApiService.classifyReceiveStatusCode(401))
        assertEquals(ReceiveResult.CLIENT_ERROR, HttpSmsApiService.classifyReceiveStatusCode(402))
        assertEquals(ReceiveResult.CLIENT_ERROR, HttpSmsApiService.classifyReceiveStatusCode(422))
        assertEquals(ReceiveResult.RETRYABLE_ERROR, HttpSmsApiService.classifyReceiveStatusCode(500))
        assertEquals(ReceiveResult.RETRYABLE_ERROR, HttpSmsApiService.classifyReceiveStatusCode(503))
    }

    @Test
    fun resolveSenderAddress_prefersE164AndIgnoresInsertToken() {
        assertEquals("+15551234567", MmsParser.resolveSenderAddress("5551234567", "+15551234567"))
        assertEquals("+15551234567", MmsParser.resolveSenderAddress(PduHeaders.FROM_INSERT_ADDRESS_TOKEN_STR, "+15551234567"))
        assertEquals("+15559998888", MmsParser.resolveSenderAddress("+15559998888", ""))
    }

    @Test
    fun parsePushData_parsesRetrieveConfAndFiltersSmil() {
        val jpegBytes = byteArrayOf(0xFF.toByte(), 0xD8.toByte(), 0x01, 0x02, 0xFF.toByte(), 0xD9.toByte())
        val pduBytes = buildRetrieveConfBytes(
            from = "+15551234567/TYPE=PLMN",
            text = "Picture attached",
            jpegBytes = jpegBytes
        )

        val parsed = MmsParser.parsePushData(pduBytes)

        assertTrue("Expected Retrieved PDU, got $parsed", parsed is ParsedMmsPdu.Retrieved)
        val retrieved = parsed as ParsedMmsPdu.Retrieved
        assertEquals("+15551234567", retrieved.from)
        assertEquals("Picture attached", retrieved.content)
        assertEquals(1, retrieved.attachments.size)
        assertEquals("image/jpeg", retrieved.attachments[0].contentType)
        assertArrayEquals(jpegBytes, retrieved.attachments[0].data)
    }

    @Test
    fun extractContentAndAttachments_enforcesTotalSizeAndCountLimits() {
        val oneMb = ByteArray(1024 * 1024) { 7 }
        val fourOneMbParts = (1..4).map { idx ->
            MmsPartInput("image/jpeg", null, oneMb, 0, "img_$idx.jpg", null, null, null)
        }

        // 2 * 1 MiB raw = ~2.67 MiB base64 (fits under 4 MiB Fiber body limit); 3 * 1 MiB = 4 MiB base64 (exceeds budget)
        val sizeCapped = MmsParser.extractContentAndAttachments(fourOneMbParts)
        assertEquals(2, sizeCapped.attachments.size)

        val oneAndHalfMb = ByteArray(Constants.MAX_MMS_ATTACHMENT_SIZE.toInt()) { 9 }
        val twoMaxParts = listOf(
            MmsPartInput("image/jpeg", null, oneAndHalfMb, 0, "a.jpg", null, null, null),
            MmsPartInput("image/jpeg", null, oneAndHalfMb, 0, "b.jpg", null, null, null)
        )
        val fiberBodyCapped = MmsParser.extractContentAndAttachments(twoMaxParts)
        assertEquals(1, fiberBodyCapped.attachments.size)

        val small = byteArrayOf(1, 2, 3)
        val twelveParts = (1..12).map { idx ->
            MmsPartInput("image/png", null, small, 0, "s_$idx.png", null, null, null)
        }

        val countCapped = MmsParser.extractContentAndAttachments(twelveParts)
        assertEquals(Constants.MAX_MMS_ATTACHMENT_COUNT, countCapped.attachments.size)
    }

    @Test
    fun resolveExactCandidateMatch_retiresProcessedAndDefersInFlightInsteadOfFallingBack() {
        val nowMs = 7_000_000L
        val exactProcessed = MmsInboxCandidate(id = 70, transactionId = "T70", contentLocation = "http://mms/70", dateSeconds = 7000, from = "+15551234567", subscriptionId = 1)
        val exactInFlight = MmsInboxCandidate(id = 71, transactionId = "T71", contentLocation = "http://mms/71", dateSeconds = 7001, from = "+15551234567", subscriptionId = 1)

        assertEquals(
            ExactCandidateResolution.AlreadyProcessed,
            MmsParser.resolveExactCandidateMatch(
                candidates = listOf(exactProcessed),
                expectedSubscriptionId = 1,
                expectedContentLocation = "http://mms/70",
                maxExistingMmsId = 69L,
                receivedAtMillis = nowMs,
                processedIds = setOf(70L),
                inFlightIds = emptySet()
            )
        )
        assertEquals(
            ExactCandidateResolution.InFlight,
            MmsParser.resolveExactCandidateMatch(
                candidates = listOf(exactInFlight),
                expectedSubscriptionId = 1,
                expectedContentLocation = "http://mms/71",
                maxExistingMmsId = 69L,
                receivedAtMillis = nowMs,
                processedIds = emptySet(),
                inFlightIds = setOf(71L)
            )
        )
        assertEquals(
            ExactCandidateResolution.Available(exactInFlight),
            MmsParser.resolveExactCandidateMatch(
                candidates = listOf(exactInFlight),
                expectedSubscriptionId = 1,
                expectedContentLocation = "http://mms/71",
                maxExistingMmsId = 69L,
                receivedAtMillis = nowMs,
                processedIds = emptySet(),
                inFlightIds = emptySet()
            )
        )
    }

    @Test
    fun resolveExactCandidateMatch_ignoresHistoricalOrConflictingTransactionIdReuse() {
        val nowMs = 10_000_000L
        val conflictingLocation = MmsInboxCandidate(
            id = 50,
            transactionId = "REUSED_TR",
            contentLocation = "http://mms/old-location",
            dateSeconds = 10_000L,
            from = "+15551234567",
            subscriptionId = 1
        )
        assertEquals(
            ExactCandidateResolution.NoMatch,
            MmsParser.resolveExactCandidateMatch(
                candidates = listOf(conflictingLocation),
                expectedSubscriptionId = 1,
                expectedContentLocation = "http://mms/new-location",
                maxExistingMmsId = 80L,
                receivedAtMillis = nowMs,
                processedIds = setOf(50L),
                inFlightIds = emptySet()
            )
        )

        val historicalRow = MmsInboxCandidate(
            id = 12,
            transactionId = "REUSED_TR",
            contentLocation = null,
            dateSeconds = 10_000L - 3600L, // 1 hour older than notification and <= maxExistingMmsId
            from = "+15551234567",
            subscriptionId = 1
        )
        assertEquals(
            ExactCandidateResolution.NoMatch,
            MmsParser.resolveExactCandidateMatch(
                candidates = listOf(historicalRow),
                expectedSubscriptionId = 1,
                expectedContentLocation = "http://mms/new-location",
                maxExistingMmsId = 80L,
                receivedAtMillis = nowMs,
                processedIds = setOf(12L),
                inFlightIds = emptySet()
            )
        )
    }

    @Test
    fun phoneNumbersMatch_doesNotConflateEmailOrAlphanumericSenders() {
        assertFalse(MmsParser.phoneNumbersMatch("alice1@example.com", "bob1@example.net"))
        assertTrue(MmsParser.phoneNumbersMatch("Alice@Example.com", "alice@example.com"))
        assertFalse(MmsParser.phoneNumbersMatch("Bank1", "Shop1"))
        assertTrue(MmsParser.phoneNumbersMatch("+15551234567", "(555) 123-4567"))
    }

    @Test
    fun phoneNumbersMatch_normalizesNationalTrunkPrefixesWithLibphonenumber() {
        assertTrue(MmsParser.phoneNumbersMatch("+447700900123", "07700900123", ownerPhoneNumber = "+447700900000"))
        assertTrue(MmsParser.phoneNumbersMatch("+447700900123", "07700900123"))
        assertTrue(MmsParser.phoneNumbersMatch("+33612345678", "06 12 34 56 78"))
        assertFalse(MmsParser.phoneNumbersMatch("+447700900123", "+447700900124"))
    }

    @Test
    fun isReservedByOtherPendingRecord_preventsSenderFallbackFromStealingExactMatch() {
        val candidateB = MmsInboxCandidate(
            id = 202L,
            transactionId = "TR_B",
            contentLocation = "http://mms/b",
            dateSeconds = 2000L,
            from = "+15551234567",
            subscriptionId = 1
        )
        val pendingB = PendingMmsRecord(
            sim = "SIM1",
            to = "+15550001111",
            from = "+15551234567",
            timestamp = "2026-12-13T12:00:00.000000000Z",
            transactionId = "TR_B",
            contentLocation = "http://mms/b",
            subscriptionId = 1,
            maxExistingMmsId = 200L,
            receivedAtMillis = 2_000_000L,
            accountFingerprint = "fp-1"
        )
        val pendingOtherSim = pendingB.copy(sim = "SIM2", subscriptionId = 2)

        assertTrue(MmsParser.isReservedByOtherPendingRecord(candidateB, listOf(pendingB)))
        assertFalse(MmsParser.isReservedByOtherPendingRecord(candidateB, listOf(pendingOtherSim)))
    }

    @Test
    fun pendingMmsRecord_upsertPreservesOriginalSnapshotAndDoesNotEvictUnfinishedRecords() {
        val original = PendingMmsRecord(
            sim = "SIM1",
            to = "+15550001111",
            from = "+15552223333",
            timestamp = "2026-12-13T12:00:00.000000000Z",
            transactionId = "TR0",
            contentLocation = "http://mms/0",
            subscriptionId = 1,
            maxExistingMmsId = 100L,
            receivedAtMillis = 1000L,
            accountFingerprint = "fp-1",
            matchedMmsId = 101L
        )
        val duplicate = original.copy(
            timestamp = "2026-12-13T12:01:00.000000000Z",
            maxExistingMmsId = 101L,
            receivedAtMillis = 61_000L,
            matchedMmsId = null
        )

        val (effective, updatedList) = PendingMmsRecord.upsertPreservingExisting(listOf(original), duplicate)
        assertEquals(original, effective)
        assertEquals(listOf(original), updatedList)

        var list = listOf(original)
        for (i in 1..25) {
            val next = original.copy(transactionId = "TR$i", contentLocation = "http://mms/$i", matchedMmsId = null)
            list = PendingMmsRecord.upsertPreservingExisting(list, next).second
        }
        assertEquals(26, list.size)
        assertEquals(101L, PendingMmsRecord.deserializeList(PendingMmsRecord.serializeList(list)).first().matchedMmsId)
    }

    @Test
    fun pendingMmsRecord_tryBindMmsId_enforcesExclusiveOwnershipAndReservation() {
        val recordA = PendingMmsRecord(
            sim = "SIM1",
            to = "+15550001111",
            from = "+15551234567",
            timestamp = "2026-12-13T12:00:00.000000000Z",
            transactionId = "TR_A",
            contentLocation = "http://mms/a",
            subscriptionId = 1,
            maxExistingMmsId = 100L,
            receivedAtMillis = 10_000_000L,
            accountFingerprint = "fp-1"
        )
        val recordB = recordA.copy(transactionId = "TR_B", contentLocation = "http://mms/b")
        val candidateFallback = MmsInboxCandidate(
            id = 101L,
            transactionId = "REWRITTEN",
            contentLocation = null,
            dateSeconds = 10_001L,
            from = "+15551234567",
            subscriptionId = 1
        )
        val candidateExactB = MmsInboxCandidate(
            id = 102L,
            transactionId = "TR_B",
            contentLocation = "http://mms/b",
            dateSeconds = 10_002L,
            from = "+15551234567",
            subscriptionId = 1
        )

        val initial = listOf(recordA, recordB)

        // A cannot bind B's exact-match candidate via sender fallback
        val reservedAttempt = PendingMmsRecord.tryBindMmsId(initial, recordA.uniqueKey(), candidateExactB, usedSenderFallback = true)
        assertNull(reservedAttempt)

        // A binds fallback row 101 atomically
        val boundA = PendingMmsRecord.tryBindMmsId(initial, recordA.uniqueKey(), candidateFallback, usedSenderFallback = true)
        assertNotNull(boundA)
        assertEquals(101L, boundA!!.first.matchedMmsId)

        // B cannot bind row 101 because A already owns matchedMmsId=101
        val conflictB = PendingMmsRecord.tryBindMmsId(boundA.second, recordB.uniqueKey(), candidateFallback, usedSenderFallback = true)
        assertNull(conflictB)

        // A cannot bind a different row 102 once bound to 101
        val secondForA = PendingMmsRecord.tryBindMmsId(boundA.second, recordA.uniqueKey(), candidateExactB, usedSenderFallback = false)
        assertNull(secondForA)

        // A can re-bind its own row 101 on retry
        val retryA = PendingMmsRecord.tryBindMmsId(boundA.second, recordA.uniqueKey(), candidateFallback, usedSenderFallback = false)
        assertNotNull(retryA)
        assertEquals(101L, retryA!!.first.matchedMmsId)
    }

    @Test
    fun computePreNotificationWatermark_doesNotExcludeAlreadyDownloadedRecentMms() {
        // Historical row 100 was older than cutoff; row 101 arrived 1s before WAP_PUSH_RECEIVED.
        assertEquals(100L, MmsParser.computePreNotificationWatermark(preCutoffMaxId = 100L, baselineMmsId = 90L))
        // Respects startup/login/activation baseline floor so pre-activation rows are never picked up.
        assertEquals(105L, MmsParser.computePreNotificationWatermark(preCutoffMaxId = 100L, baselineMmsId = 105L))

        // Rewind cutoff never crosses backward before the moment forwarding was enabled.
        val receivedAtMs = 1_000_000L // 1000s -> 30s rewind = 970s
        assertEquals(970L, MmsParser.computePreNotificationCutoffSeconds(receivedAtMs, forwardingEnabledAtMillis = 900_000L))
        assertEquals(995L, MmsParser.computePreNotificationCutoffSeconds(receivedAtMs, forwardingEnabledAtMillis = 995_000L))
    }

    @Test
    fun processedMmsLedger_retainsEntriesWithinTtlWithoutCountEviction() {
        val now = 20_000_000_000L
        var ledger = emptyMap<Long, Long>()
        for (id in 1L..60L) {
            ledger = MmsParser.recordProcessedMmsId(ledger, id, now - 1000L)
        }
        // Add an expired entry older than PENDING_MMS_TTL_MS
        ledger = MmsParser.recordProcessedMmsId(ledger, 999L, now - Constants.PENDING_MMS_TTL_MS - 5000L)

        val serialized = MmsParser.serializeProcessedMmsLedger(ledger)
        val parsed = MmsParser.deserializeProcessedMmsLedger(serialized, now)

        assertEquals(60, parsed.size)
        assertTrue(1L in parsed)
        assertTrue(60L in parsed)
        assertFalse(999L in parsed)
    }

    @Test
    fun prepareContentForUpload_capsPlainAndEncryptedCaptionsWithinApiLimit() {
        val longPlain = "a".repeat(2500)
        val preparedPlain = MmsParser.prepareContentForUpload(longPlain, encrypted = false, encryptionKey = null)
        assertEquals(Constants.MAX_MESSAGE_CONTENT_LENGTH, preparedPlain.length)

        val longUnicode = "\uD83D\uDE00".repeat(600) // 600 4-byte emoji = 2400 UTF-8 bytes
        val preparedEncrypted = MmsParser.prepareContentForUpload(longUnicode, encrypted = true, encryptionKey = "secret-key")
        assertTrue("Encrypted caption length ${preparedEncrypted.length} exceeded 2048", preparedEncrypted.length <= Constants.MAX_MESSAGE_CONTENT_LENGTH)
        val decrypted = Encrypter.decrypt("secret-key", preparedEncrypted)
        assertTrue(decrypted.isNotEmpty())
        assertTrue(longUnicode.startsWith(decrypted))
    }

    @Test
    fun computeAccountFingerprint_changesAcrossAccountsAndServers() {
        val a = MmsParser.computeAccountFingerprint("https://api.httpsms.com", "key-a")
        val b = MmsParser.computeAccountFingerprint("https://api.httpsms.com", "key-b")
        val c = MmsParser.computeAccountFingerprint("https://selfhosted.example", "key-a")

        assertTrue(a.isNotBlank())
        assertFalse(a == b)
        assertFalse(a == c)
    }

    @Test
    fun encrypter_roundTripsEmptyContentForPictureOnlyMms() {
        val encrypted = Encrypter.encrypt("secret-key", "")
        assertEquals("", Encrypter.decrypt("secret-key", encrypted))
    }

    /**
     * Builds a real OMA-MMS binary M-Notification.ind WAP push PDU.
     * Header encodings per OMA-MMS-ENC-V1_3:
     * - 0x8C (X-Mms-Message-Type): 0x82 (m-notification-ind = 130)
     * - 0x98 (X-Mms-Transaction-Id): Text-string (null-terminated)
     * - 0x8D (X-Mms-MMS-Version): 0x92 (v1.2)
     * - 0x89 (From): Value-length (0x80 Address-present-token Encoded-string | 0x81 Insert-address-token)
     * - 0x8A (X-Mms-Message-Class): 0x80 (Personal)
     * - 0x8E (X-Mms-Message-Size): Long-integer (len=1, value=0x64)
     * - 0x88 (X-Mms-Expiry): Value-length 0x81 (Relative-token) Long-integer
     * - 0x83 (X-Mms-Content-Location): Text-string (null-terminated)
     */
    private fun buildNotificationIndBytes(
        transactionId: String,
        from: String?,
        contentLocation: String
    ): ByteArray {
        val out = ByteArrayOutputStream()

        // X-Mms-Message-Type: M-Notification.ind (130 -> 0x82)
        out.write(0x8C)
        out.write(0x82)

        // X-Mms-Transaction-Id
        out.write(0x98)
        out.write(transactionId.toByteArray(Charsets.US_ASCII))
        out.write(0x00)

        // X-Mms-MMS-Version: 1.2 (0x92)
        out.write(0x8D)
        out.write(0x92)

        // From
        out.write(0x89)
        if (from != null) {
            val addrBytes = from.toByteArray(Charsets.US_ASCII)
            out.write(1 + addrBytes.size + 1) // Value-length
            out.write(0x80) // Address-present-token
            out.write(addrBytes)
            out.write(0x00)
        } else {
            out.write(0x01) // Value-length = 1
            out.write(0x81) // Insert-address-token
        }

        // X-Mms-Message-Class: Personal (0x80)
        out.write(0x8A)
        out.write(0x80)

        // X-Mms-Message-Size: 100 bytes
        out.write(0x8E)
        out.write(0x01)
        out.write(0x64)

        // X-Mms-Expiry: relative 3600s
        out.write(0x88)
        out.write(0x04) // Value-length
        out.write(0x81) // Relative-token
        out.write(0x02) // Long-integer length = 2
        out.write(0x0E)
        out.write(0x10)

        // X-Mms-Content-Location
        out.write(0x83)
        out.write(contentLocation.toByteArray(Charsets.US_ASCII))
        out.write(0x00)

        return out.toByteArray()
    }

    /**
     * Builds a real OMA-MMS binary M-Retrieve.conf PDU containing three parts:
     * application/smil (must be ignored), text/plain, and image/jpeg.
     */
    private fun buildRetrieveConfBytes(
        from: String,
        text: String,
        jpegBytes: ByteArray
    ): ByteArray {
        val out = ByteArrayOutputStream()

        // X-Mms-Message-Type: M-Retrieve.conf (132 -> 0x84)
        out.write(0x8C)
        out.write(0x84)

        // X-Mms-Transaction-Id
        out.write(0x98)
        out.write("RETR123".toByteArray(Charsets.US_ASCII))
        out.write(0x00)

        // X-Mms-MMS-Version: 1.2 (0x92)
        out.write(0x8D)
        out.write(0x92)

        // Date (0x85): Long-integer len=4
        out.write(0x85)
        out.write(0x04)
        out.write(0x65)
        out.write(0x00)
        out.write(0x00)
        out.write(0x01)

        // From (0x89)
        out.write(0x89)
        val addrBytes = from.toByteArray(Charsets.US_ASCII)
        out.write(1 + addrBytes.size + 1)
        out.write(0x80)
        out.write(addrBytes)
        out.write(0x00)

        // Content-Type (0x84): application/vnd.wap.multipart.related (0x33 -> 0xB3)
        out.write(0x84)
        out.write(0xB3)

        // Multipart body: 3 parts
        out.write(0x03)

        // Part 1: application/smil (unassigned text content-type)
        val smilCt = "application/smil".toByteArray(Charsets.US_ASCII) + byteArrayOf(0x00)
        val smilData = "<smil><body/></smil>".toByteArray(Charsets.UTF_8)
        out.write(smilCt.size)
        out.write(smilData.size)
        out.write(smilCt)
        out.write(smilData)

        // Part 2: text/plain (well-known 0x03 -> 0x83)
        val textData = text.toByteArray(Charsets.UTF_8)
        out.write(0x01) // header len = 1
        out.write(textData.size)
        out.write(0x83)
        out.write(textData)

        // Part 3: image/jpeg (well-known 0x1E -> 0x9E)
        out.write(0x01) // header len = 1
        out.write(jpegBytes.size)
        out.write(0x9E)
        out.write(jpegBytes)

        return out.toByteArray()
    }
}
