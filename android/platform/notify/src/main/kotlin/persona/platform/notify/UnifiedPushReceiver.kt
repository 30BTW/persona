package persona.platform.notify

import android.content.BroadcastReceiver
import android.content.ComponentName
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager

/** Handles UnifiedPush distributor callbacks delivered to [UnifiedPushReceiver]. */
interface UnifiedPushEventListener {
    fun onNewEndpoint(context: Context, instance: String, endpoint: String)
    fun onMessage(context: Context, instance: String, message: ByteArray)
    fun onRegistrationFailed(context: Context, instance: String, reason: String)
    fun onUnregistered(context: Context, instance: String)
}

/**
 * UnifiedPush v2 connector actions, extras and receiver lifecycle helpers.
 * [UnifiedPushReceiver] ships disabled in the manifest (`android:enabled="false"`) and is enabled
 * explicitly when the user activates UnifiedPush.
 */
object UnifiedPushConnector {
    const val ACTION_NEW_ENDPOINT = "org.unifiedpush.android.connector.NEW_ENDPOINT"
    const val ACTION_MESSAGE = "org.unifiedpush.android.connector.MESSAGE"
    const val ACTION_REGISTRATION_FAILED = "org.unifiedpush.android.connector.REGISTRATION_FAILED"
    const val ACTION_UNREGISTERED = "org.unifiedpush.android.connector.UNREGISTERED"

    const val ACTION_REGISTER = "org.unifiedpush.android.distributor.REGISTER"
    const val ACTION_UNREGISTER = "org.unifiedpush.android.distributor.UNREGISTER"

    const val EXTRA_TOKEN = "token"
    const val EXTRA_ENDPOINT = "endpoint"
    const val EXTRA_BYTES_MESSAGE = "bytesMessage"
    const val EXTRA_MESSAGE = "message"
    const val EXTRA_REASON = "reason"
    const val EXTRA_APPLICATION = "application"

    @Volatile
    var listener: UnifiedPushEventListener? = null

    fun setReceiverEnabled(context: Context, enabled: Boolean) {
        val state = if (enabled) PackageManager.COMPONENT_ENABLED_STATE_ENABLED
        else PackageManager.COMPONENT_ENABLED_STATE_DISABLED
        context.packageManager.setComponentEnabledSetting(
            ComponentName(context, UnifiedPushReceiver::class.java),
            state,
            PackageManager.DONT_KILL_APP,
        )
    }

    fun requestRegistration(context: Context, distributorPackage: String, instance: String) {
        setReceiverEnabled(context, true)
        val intent = Intent(ACTION_REGISTER).apply {
            `package` = distributorPackage
            putExtra(EXTRA_TOKEN, instance)
            putExtra(EXTRA_APPLICATION, context.packageName)
        }
        context.sendBroadcast(intent)
    }

    fun requestUnregistration(context: Context, distributorPackage: String, instance: String) {
        val intent = Intent(ACTION_UNREGISTER).apply {
            `package` = distributorPackage
            putExtra(EXTRA_TOKEN, instance)
            putExtra(EXTRA_APPLICATION, context.packageName)
        }
        context.sendBroadcast(intent)
    }
}

/**
 * Receives UnifiedPush distributor broadcasts (`NEW_ENDPOINT`, `MESSAGE`, `REGISTRATION_FAILED`,
 * `UNREGISTERED`) and forwards them to [UnifiedPushConnector.listener].
 */
class UnifiedPushReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent?) {
        val action = intent?.action ?: return
        val listener = UnifiedPushConnector.listener ?: return
        val instance = intent.getStringExtra(UnifiedPushConnector.EXTRA_TOKEN).orEmpty()
        when (action) {
            UnifiedPushConnector.ACTION_NEW_ENDPOINT -> {
                val endpoint = intent.getStringExtra(UnifiedPushConnector.EXTRA_ENDPOINT).orEmpty().trim()
                if (endpoint.isNotEmpty()) {
                    listener.onNewEndpoint(context, instance, endpoint)
                }
            }
            UnifiedPushConnector.ACTION_MESSAGE -> {
                val bytes = intent.getByteArrayExtra(UnifiedPushConnector.EXTRA_BYTES_MESSAGE)
                    ?: intent.getStringExtra(UnifiedPushConnector.EXTRA_MESSAGE)?.toByteArray(Charsets.UTF_8)
                    ?: return
                if (bytes.isNotEmpty()) {
                    listener.onMessage(context, instance, bytes)
                }
            }
            UnifiedPushConnector.ACTION_REGISTRATION_FAILED -> {
                val reason = intent.getStringExtra(UnifiedPushConnector.EXTRA_REASON).orEmpty()
                listener.onRegistrationFailed(context, instance, reason)
            }
            UnifiedPushConnector.ACTION_UNREGISTERED -> {
                listener.onUnregistered(context, instance)
            }
        }
    }
}
