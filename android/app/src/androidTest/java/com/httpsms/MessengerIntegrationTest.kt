package com.httpsms

import android.Manifest
import android.content.ContentUris
import android.content.Context
import android.content.ContextWrapper
import android.content.Intent
import android.content.pm.PackageManager
import android.net.Uri
import android.provider.Telephony.Sms
import androidx.lifecycle.ViewModelProvider
import androidx.test.core.app.ActivityScenario
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import com.google.firebase.messaging.FirebaseMessaging
import com.httpsms.ui.messages.MessagesViewModel
import com.httpsms.ui.messages.Setup
import com.httpsms.ui.settings.SettingsViewModel
import org.junit.Assert.*
import org.junit.Assume.assumeTrue
import org.junit.Test
import org.junit.runner.RunWith
import java.net.URI
import java.util.UUID

@RunWith(AndroidJUnit4::class)
internal class MessengerIntegrationTest {
    private val app = InstrumentationRegistry.getInstrumentation().targetContext

    private fun disconnected() {
        assumeTrue(Settings.getApiKeyOrDefault(app).isBlank() && !CloudSession.connected(app))
    }

    private fun disposable() {
        assumeTrue(InstrumentationRegistry.getArguments().getString("disposableSmsFixture") == "true")
        disconnected()
    }

    @Test fun launcherColdStartWithoutRoleStaysLocalAndDoesNotRequestRegistration() {
        disconnected()
        assumeTrue(!SmsAccess.isDefault(app))
        val launch = checkNotNull(app.packageManager.getLaunchIntentForPackage(app.packageName))
        ActivityScenario.launch<MessagesActivity>(launch).use { scenario ->
            scenario.onActivity {
                val model = ViewModelProvider(it)[MessagesViewModel::class.java]
                assertTrue(model.setup in listOf(Setup.Role, Setup.Unavailable, Setup.Unsupported))
                assertNull(model.editor)
                assertFalse(CloudSession.connected(it))
                assertFalse(FirebaseMessaging.getInstance().isAutoInitEnabled)
            }
        }
    }

    @Test fun notificationOpensItsThreadAndSendToOnlyPrefillsDraft() {
        disconnected()
        assumeTrue(!SmsAccess.isDefault(app))
        val first = checkNotNull(MessageAlerts.openIntent(app, 91))
        val second = checkNotNull(MessageAlerts.openIntent(app, 92))
        assertFalse(first.filterEquals(second))
        ActivityScenario.launch<MessagesActivity>(second).use { scenario ->
            scenario.onActivity {
                val model = ViewModelProvider(it)[MessagesViewModel::class.java]
                assertEquals(92L, model.editor?.thread)
                assertNull(it.intent.extras)
                assertNotEquals(Setup.Ready, model.setup)
            }
        }
        val draft = Intent(Intent.ACTION_SENDTO, Uri.parse("smsto:5550100?body=fixture"), app, MessagesActivity::class.java)
            .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
        ActivityScenario.launch<MessagesActivity>(draft).use { scenario ->
            scenario.recreate()
            scenario.onActivity {
                val editor = checkNotNull(ViewModelProvider(it)[MessagesViewModel::class.java].editor)
                assertEquals("5550100", editor.draft.address)
                assertEquals("fixture", editor.draft.text)
                assertFalse(editor.busy)
            }
        }
    }

    @Test fun nonDefaultObserverIsDirectOnlyAndCannotOpenLocalInbox() {
        assumeTrue(!SmsAccess.isDefault(app))
        val observer = Intent(Sms.Intents.SMS_RECEIVED_ACTION).setPackage(app.packageName)
        val registered = app.packageManager.queryBroadcastReceivers(observer, 0)
            .any { it.activityInfo.name == "com.httpsms.ReceivedReceiver" &&
                it.activityInfo.permission == Manifest.permission.BROADCAST_SMS }
        assertEquals(BuildConfig.FLAVOR == "direct", registered)
        assertTrue(MessageStore.threads(app, 1).isEmpty())
        assertFalse(app.localAccess())
    }

    @Test fun missingReadPermissionBlocksHistoryEvenWithRole() {
        assumeTrue(SmsAccess.isDefault(app))
        val denied = object : ContextWrapper(app) {
            override fun checkSelfPermission(permission: String) =
                if (permission == Manifest.permission.READ_SMS) PackageManager.PERMISSION_DENIED
                else super.checkSelfPermission(permission)
        }
        assertTrue(Manifest.permission.READ_SMS in SmsAccess.missingPermissions(denied))
        assertFalse(denied.localAccess())
        assertTrue(MessageStore.messages(denied, 91, 1).isEmpty())
    }

    @Test fun restartAfterProviderCommitReusesOnlyTheSyntheticInboxRow() {
        disposable()
        assumeTrue(app.localAccess())
        val body = "httpSMS test ${UUID.randomUUID()}"
        val now = System.currentTimeMillis()
        val text = IncomingText("+12025550100", body, now)
        fun insert() = MessageStore.insertSms(app, -1, text, now)
        val ids = mutableSetOf<Long>()
        try {
            val id = insert().also { ids.add(it) }
            assertEquals(id, insert().also { ids.add(it) })
            val row = checkNotNull(MessageStore.get(app, false, id))
            assertFalse(row.read)
            assertFalse(row.cloud)
            MessageAlerts.display(row)
            MessageStore.markRead(app, listOf(row))
            assertTrue(checkNotNull(MessageStore.get(app, false, id)).read)
        } finally {
            MessageAlerts.display(null)
            ids.forEach {
                app.contentResolver.delete(ContentUris.withAppendedId(Sms.CONTENT_URI, it),
                    "body = ? AND creator = ?", arrayOf(body, app.packageName))
            }
        }
    }

    @Test fun scopedTogglesAndLogoutCannotTransferWorkToAnotherAccount() {
        disposable()
        val config = CloudConfig("test-api-key", URI("https://example.invalid"),
            mapOf(0 to "+12025550100", 1 to "+12025550101"), mapOf(0 to 91, 1 to 92))
        val old = SessionStamp("first", 100)
        val deviceToken = "test-fcm-token"
        val role = SmsAccess.isDefault(app)
        try {
            Settings.saveCloud(app, config, "one", deviceToken, old)
            val model = SettingsViewModel()
            model.setIncomingSIM1Enabled(app, false)
            model.setIncomingSIM1Enabled(app, true)
            model.setIncomingCallEventsSIM2Enabled(app, true)
            assertEquals(old.id, Settings.session(app)?.id)
            assertEquals(100L, Settings.session(app)?.startedAt)
            assertTrue(Settings.since(app, Constants.SIM1, GatewayFeature.INCOMING) > 100)
            assertEquals(0L, Settings.since(app, Constants.SIM1, GatewayFeature.ACTIVE))
            assertEquals(0L, Settings.since(app, Constants.SIM2, GatewayFeature.INCOMING))
            Settings.setFeature(app, Constants.SIM1, GatewayFeature.ACTIVE, false)
            Settings.setFeature(app, Constants.SIM1, GatewayFeature.ACTIVE, true)
            assertTrue(Settings.since(app, Constants.SIM1, GatewayFeature.CALLS) > 100)
            assertEquals(0L, Settings.since(app, Constants.SIM2, GatewayFeature.ACTIVE))
            CloudSession.logout(app)
            assertNull(Settings.session(app))
            assertTrue(Settings.registered(app).isEmpty())
            assertTrue(Settings.getApiKeyOrDefault(app).isEmpty())
            assertEquals(role, SmsAccess.isDefault(app))
            Settings.saveCloud(app, config, "two", deviceToken, SessionStamp("second", 200))
            CloudSession.reject(app, old.id)
            assertEquals("second", Settings.session(app)?.id)
            assertEquals("two", Settings.getUserID(app))
            assertNull(ForwardTicket("first", 91, !role).registeredSim(app, 100))
        } finally {
            CloudSession.logout(app)
        }
    }
}
