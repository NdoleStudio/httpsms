package com.httpsms

import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class AccessPolicyTest {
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

    @Test fun onlyLegacyDirectInstallsCanRevalidateWithoutFreshConsent() {
        assertTrue(AccessPolicy.canMigrate("direct", null, "key", "number"))
        assertFalse(AccessPolicy.canMigrate("play", null, "key", "number"))
        assertFalse(AccessPolicy.canMigrate("play", "direct", "key", "number"))
        assertFalse(AccessPolicy.canMigrate("direct", "play", "key", "number"))
        assertFalse(AccessPolicy.canMigrate("direct", null, "key", ""))
    }

    @Test fun tokenRefreshCannotChangeOwnerOrResumeAfterLogout() {
        val original = SessionStamp("login", 1234)
        assertTrue(original.acceptsRefresh("login", "a", listOf("a", "a")))
        assertFalse(original.acceptsRefresh("login", "a", listOf("b")))
        assertFalse(original.acceptsRefresh("next", "a", listOf("a")))
        assertFalse(original.acceptsRefresh(null, "a", listOf("a")))
    }

    @Test fun changedSubscriptionRequiresReconnectButUnavailableMappingOnlyPauses() {
        assertTrue(AccessPolicy.changed(mapOf(0 to 3), mapOf(0 to 7)))
        assertTrue(AccessPolicy.changed(mapOf(0 to 3), mapOf(1 to 3)))
        assertFalse(AccessPolicy.changed(mapOf(0 to 3, 1 to 7), mapOf(0 to 3)))
        assertFalse(AccessPolicy.changed(mapOf(0 to 3), null))
    }
}
