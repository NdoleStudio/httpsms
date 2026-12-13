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
            MmsInboxCandidate(id = 10, transactionId = "OLD", contentLocation = null, dateSeconds = 1000, from = "+15551234567"),
            MmsInboxCandidate(id = 11, transactionId = "T123", contentLocation = null, dateSeconds = 1005, from = "+15551234567")
        )

        val matched = MmsParser.selectMatchingCandidate(
            candidates = candidates,
            transactionId = "T123",
            contentLocation = "http://mms.example/1",
            expectedFrom = "+15551234567",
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
            MmsInboxCandidate(id = 20, transactionId = "CARRIER_NEW_TR", contentLocation = "http://mms.example/abc", dateSeconds = 2000, from = "+15559990000")
        )

        val matched = MmsParser.selectMatchingCandidate(
            candidates = candidates,
            transactionId = "NOTIF_TR",
            contentLocation = "http://mms.example/abc",
            expectedFrom = "+15559990000",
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
            MmsInboxCandidate(id = 30, transactionId = "OLD_TR", contentLocation = null, dateSeconds = 3000, from = "5551234567"),
            MmsInboxCandidate(id = 31, transactionId = "OTHER_TR", contentLocation = null, dateSeconds = 3010, from = "+15550009999"),
            MmsInboxCandidate(id = 32, transactionId = "RETR_TR", contentLocation = null, dateSeconds = 3011, from = "(555) 123-4567")
        )

        val matched = MmsParser.selectMatchingCandidate(
            candidates = candidates,
            transactionId = "NOTIF_TR",
            contentLocation = "http://mms.example/xyz",
            expectedFrom = "+15551234567",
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
            MmsInboxCandidate(id = 30, transactionId = "OLD_TR", contentLocation = null, dateSeconds = 3000, from = "+15551234567"),
            MmsInboxCandidate(id = 31, transactionId = "OTHER_TR", contentLocation = null, dateSeconds = 3010, from = "+15559998888")
        )

        val matched = MmsParser.selectMatchingCandidate(
            candidates = candidates,
            transactionId = "NOTIF_TR",
            contentLocation = "http://mms.example/xyz",
            expectedFrom = "+15551234567",
            maxExistingMmsId = 30,
            receivedAtMillis = 3010_000L,
            processedIds = emptySet()
        )

        assertNull(matched)
    }

    @Test
    fun selectMatchingCandidate_skipsAlreadyProcessedIds() {
        val candidates = listOf(
            MmsInboxCandidate(id = 40, transactionId = "T40", contentLocation = "http://mms.example/40", dateSeconds = 4000, from = "+15551234567")
        )

        val matched = MmsParser.selectMatchingCandidate(
            candidates = candidates,
            transactionId = "T40",
            contentLocation = "http://mms.example/40",
            expectedFrom = "+15551234567",
            maxExistingMmsId = 39,
            receivedAtMillis = 4000_000L,
            processedIds = setOf(40L)
        )

        assertNull(matched)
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

        val sizeCapped = MmsParser.extractContentAndAttachments(fourOneMbParts)
        assertEquals(3, sizeCapped.attachments.size)

        val small = byteArrayOf(1, 2, 3)
        val twelveParts = (1..12).map { idx ->
            MmsPartInput("image/png", null, small, 0, "s_$idx.png", null, null, null)
        }

        val countCapped = MmsParser.extractContentAndAttachments(twelveParts)
        assertEquals(Constants.MAX_MMS_ATTACHMENT_COUNT, countCapped.attachments.size)
    }

    @Test
    fun encrypter_roundTripsEmptyContentForPictureOnlyMms() {
        val encrypted = Encrypter.encrypt("secret-key", "")
        assertEquals("", Encrypter.decrypt("secret-key", encrypted))
    }

    @Test
    fun buildUniqueWorkName_usesTransactionIdThenContentLocationThenTimestamp() {
        assertEquals("mms_tr_T123", MmsParser.buildUniqueWorkName("T123", "http://mms/1", 100L))
        assertTrue(MmsParser.buildUniqueWorkName("", "http://mms/1", 100L).startsWith("mms_cl_"))
        assertEquals("mms_ts_100", MmsParser.buildUniqueWorkName("", "", 100L))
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
