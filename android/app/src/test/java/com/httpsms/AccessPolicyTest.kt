package com.httpsms

import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.net.URI

internal class AccessPolicyTest {
    @Test fun playCannotUseResidualPermissionsAfterRoleLoss() {
        assertFalse(AccessPolicy.allowed(play=true, default=false, granted=true))
        assertTrue(AccessPolicy.allowed(play=true, default=true, granted=true))
        assertTrue(AccessPolicy.allowed(play=false, default=false, granted=true))
    }

    @Test fun bothFlavorsRequirePermissionsEvenWhenDefault() {
        assertFalse(AccessPolicy.allowed(play=true, default=true, granted=false))
        assertFalse(AccessPolicy.allowed(play=false, default=true, granted=false))
    }

    @Test fun preUpgradeAndPreviousLoginJobsAreRejected() {
        assertFalse(AccessPolicy.sameSession("old","new"))
        assertFalse(AccessPolicy.sameSession(null, null))
        assertFalse(AccessPolicy.sameSession("", ""))
        assertTrue(AccessPolicy.sameSession("current", "current"))
    }

    @Test fun swappedMissingAndAmbiguousSubscriptionsCannotAuthorizeRegistration() {
        val registered = mapOf(0 to 3, 1 to 5)
        assertTrue(AccessPolicy.matches(registered, mapOf(1 to 5, 0 to 3)))
        assertFalse(AccessPolicy.matches(registered, mapOf(0 to 5, 1 to 3)))
        assertFalse(AccessPolicy.matches(registered, mapOf(0 to 3)))
        assertFalse(AccessPolicy.matches(registered, null))
        assertFalse(AccessPolicy.matches(emptyMap(), emptyMap()))
        assertFalse(AccessPolicy.matches(mapOf(0 to 3, 1 to 3), mapOf(0 to 3, 1 to 3)))
        assertTrue(AccessPolicy.matches(mapOf(1 to 5), registered))
    }

    @Test fun partialRegistrationAndMixedAccountsNeverActivate() {
        assertFalse(AccessPolicy.verified(listOf("user", null), 2))
        assertFalse(AccessPolicy.verified(listOf("user"), 2))
        assertFalse(AccessPolicy.verified(listOf("user", "other"), 2))
        assertFalse(AccessPolicy.verified(listOf(""), 1))
        assertTrue(AccessPolicy.verified(listOf("user", "user"), 2))
    }

    @Test fun legacyNumbersRequireConfirmationOfTheExactCurrentSimMapping() {
        val active = mapOf(0 to 5, 1 to 7)
        assertFalse(AccessPolicy.confirmed(null, active))
        assertFalse(AccessPolicy.confirmed(emptyMap(), active))
        assertFalse(AccessPolicy.confirmed(mapOf(0 to 5), active))
        assertFalse(AccessPolicy.confirmed(mapOf(0 to 3, 1 to 7), active))
        assertTrue(AccessPolicy.confirmed(mapOf(0 to 5, 1 to 7), active))
    }

    @Test fun changedSubscriptionRequiresReconnectButUnavailableMappingOnlyPauses() {
        assertTrue(AccessPolicy.changed(mapOf(0 to 3), mapOf(0 to 7)))
        assertTrue(AccessPolicy.changed(mapOf(0 to 3), mapOf(1 to 3)))
        assertFalse(AccessPolicy.changed(mapOf(0 to 3, 1 to 7), mapOf(0 to 3)))
        assertFalse(AccessPolicy.changed(mapOf(0 to 3), null))
    }
}

internal class CloudRegistrationTest {
    private val registeredNumber = "+18005550100"

    @Test fun malformedScannedKeyCannotThrowDuringRequestConstruction() {
        val config = CloudConfig("bad\r\nkey", URI("https://example.invalid"), mapOf(0 to registeredNumber), mapOf(0 to 3))
        val api = HttpSmsApiService.registration(config) { false }
        val (phone, rejected, _) = api.updateFcmToken(registeredNumber, "SIM1", "token")
        assertNull(phone)
        assertNotNull(rejected)
    }

    @Test fun invalidRegistrationUrlCannotThrowDuringRequestConstruction() {
        val config = CloudConfig("key", URI("https://example.invalid:99999"), mapOf(0 to registeredNumber), mapOf(0 to 3))
        val api = HttpSmsApiService.registration(config) { false }
        val (phone, rejected, _) = api.updateFcmToken(registeredNumber, "SIM1", "token")
        assertNull(phone)
        assertNotNull(rejected)
    }

    @Test fun legacySettingsAreOfferedOnlyForTheOriginalDirectInstall() {
        val owner = "number"
        val directFlavor = "direct"
        assertTrue(AccessPolicy.legacyDirect(directFlavor, null, "key", owner))
        assertFalse(AccessPolicy.legacyDirect("play", null, "key", owner))
        assertFalse(AccessPolicy.legacyDirect("play", directFlavor, "key", owner))
        assertFalse(AccessPolicy.legacyDirect(directFlavor, "play", "key", owner))
        assertFalse(AccessPolicy.legacyDirect(directFlavor, null, "key", ""))
    }

    @Test fun rejectEmptyControlAndNonAsciiScannedKeysBeforeFetchingToken() {
        assertTrue(AccessPolicy.validKey("key.1-2_3"))
        listOf("", " ", "bad\r\nkey", "bad\u0000key", "bad\u007f", "ä").forEach {
            assertFalse(AccessPolicy.validKey(it))
        }
    }

    @Test fun tokenRefreshCannotChangeOwnerOrResumeAfterLogout() {
        val session = "login"
        val original = SessionStamp(session, 1234)
        assertTrue(original.acceptsRefresh(session, "a", listOf("a", "a")))
        assertFalse(original.acceptsRefresh(session, "a", listOf("b")))
        assertFalse(original.acceptsRefresh("next", "a", listOf("a")))
        assertFalse(original.acceptsRefresh(null, "a", listOf("a")))
    }
}
