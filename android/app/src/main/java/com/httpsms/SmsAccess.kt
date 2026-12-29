package com.httpsms

import android.Manifest
import android.app.role.RoleManager
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Build
import android.provider.Telephony
import android.telephony.SubscriptionManager
import android.telephony.TelephonyManager
import kotlinx.coroutines.flow.MutableSharedFlow

internal object AccessPolicy {
    fun allowed(play: Boolean, default: Boolean, granted: Boolean) = granted && (!play || default)

    fun sameSession(expected: String?, current: String?) = !expected.isNullOrBlank() && expected == current

    fun matches(registered: Map<Int, Int>, active: Map<Int, Int>?): Boolean =
        registered.isNotEmpty() && active != null &&
            active.values.distinct().size == active.size &&
            registered.all { (slot, id) -> slot in 0..1 && id >= 0 && active[slot] == id }

    fun changed(registered: Map<Int, Int>, active: Map<Int, Int>?): Boolean =
        active != null && registered.any { (slot, id) ->
            active[slot] != id && (slot in active || id in active.values)
        }

    fun verified(users: List<String?>, count: Int): Boolean =
        count == users.size && !users.firstOrNull().isNullOrBlank() && users.distinct().size == 1

    fun legacyDirect(flavor: String, previous: String?, key: String, owner: String) =
        flavor == "direct" && previous == null && key.isNotBlank() && owner.isNotBlank()

    fun confirmed(approval: Map<Int, Int>?, active: Map<Int, Int>) =
        approval == active && matches(active, active)

    fun validKey(key: String) = key.isNotEmpty() && key.all { it in '!'..'~' }
}

internal object SmsAccess {
    val play = BuildConfig.FLAVOR == "play"
    internal val roleChanges = MutableSharedFlow<Unit>(extraBufferCapacity = 1)

    @Suppress("DEPRECATION")
    fun available(context: Context): Boolean = runCatching {
        if (Build.VERSION.SDK_INT >= 33) {
            context.packageManager.hasSystemFeature(PackageManager.FEATURE_TELEPHONY_MESSAGING)
        } else {
            context.getSystemService(TelephonyManager::class.java)?.isSmsCapable == true
        }
    }.getOrDefault(false)

    fun isDefault(context: Context): Boolean = runCatching {
        if (Build.VERSION.SDK_INT >= 29) {
            context.getSystemService(RoleManager::class.java)?.isRoleHeld(RoleManager.ROLE_SMS) == true
        } else {
            Telephony.Sms.getDefaultSmsPackage(context) == context.packageName
        }
    }.getOrDefault(false)

    @Suppress("DEPRECATION")
    fun roleIntent(context: Context): Intent? {
        if (!available(context)) return null
        return if (Build.VERSION.SDK_INT >= 29) {
            context.getSystemService(RoleManager::class.java)
                ?.takeIf { it.isRoleAvailable(RoleManager.ROLE_SMS) }
                ?.createRequestRoleIntent(RoleManager.ROLE_SMS)
        } else {
            Intent(Telephony.Sms.Intents.ACTION_CHANGE_DEFAULT)
                .putExtra(Telephony.Sms.Intents.EXTRA_PACKAGE_NAME, context.packageName)
        }
    }

    fun missingPermissions(context: Context) = arrayOf(
        Manifest.permission.SEND_SMS, Manifest.permission.RECEIVE_SMS,
        Manifest.permission.READ_SMS, Manifest.permission.RECEIVE_MMS,
        Manifest.permission.READ_PHONE_STATE
    ).filter { context.checkSelfPermission(it) != PackageManager.PERMISSION_GRANTED }.toTypedArray()

    fun gatewayAllowed(context: Context) = available(context) &&
        AccessPolicy.allowed(play, isDefault(context), missingPermissions(context).isEmpty())

    fun subscriptions(context: Context): Map<Int, Int>? {
        if (context.checkSelfPermission(Manifest.permission.READ_PHONE_STATE) != PackageManager.PERMISSION_GRANTED) {
            return null
        }
        return runCatching {
            val active = context.getSystemService(SubscriptionManager::class.java)
                ?.activeSubscriptionInfoList?.sortedBy { it.simSlotIndex } ?: return null
            active.associate { it.simSlotIndex to it.subscriptionId }
                .takeIf { it.size == active.size && AccessPolicy.matches(it, it) }
        }.getOrNull()
    }
}
