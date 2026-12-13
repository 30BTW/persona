package persona.platform.phonetools.control.shell

import android.os.Binder
import android.os.Parcel
import android.os.Process
import kotlin.system.exitProcess

/**
 * PR-1 uid-2000 privileged shell service foundation.
 *
 * Enforces strict caller-UID isolation and exposes identity, capability discovery, and clean
 * lifecycle teardown. Virtual display and input methods are added incrementally in PR-2.
 */
internal class PhoneControlShellService(
    private val allowedUid: Int,
    private val callingUidProvider: () -> Int = { Binder.getCallingUid() },
    private val myUidProvider: () -> Int = { Process.myUid() },
    private val myPidProvider: () -> Int = { Process.myPid() },
    private val onDestroyProcess: () -> Unit = { exitProcess(0) },
) : IPhoneControlShell.Stub() {

    private fun checkCaller() {
        val caller = callingUidProvider()
        if (caller != allowedUid && caller != myUidProvider() && caller != ShellHandoff.SHELL_UID && caller != 0) {
            throw SecurityException("caller $caller is not allowed")
        }
    }

    override fun onTransact(code: Int, data: Parcel, reply: Parcel?, flags: Int): Boolean {
        if (code >= FIRST_CALL_TRANSACTION && code <= LAST_CALL_TRANSACTION) {
            checkCaller()
        }
        return super.onTransact(code, data, reply, flags)
    }

    override fun identity(): IntArray {
        checkCaller()
        return intArrayOf(myUidProvider(), myPidProvider())
    }

    override fun capabilities(): String {
        checkCaller()
        val uid = myUidProvider()
        return listOf(CAPABILITY_SHELL_CHANNEL, "uid_$uid").joinToString(",")
    }

    override fun releaseAll() {
        checkCaller()
        // PR-1 holds no virtual display handles; kept as an idempotent teardown hook for PR-2.
    }

    override fun destroy() {
        checkCaller()
        val _ = runCatching { releaseAll() }
        onDestroyProcess()
    }

    companion object {
        const val CAPABILITY_SHELL_CHANNEL = "shell_channel"

        fun parseCapabilities(raw: String?): Set<String> =
            raw.orEmpty()
                .split(',')
                .map(String::trim)
                .filter(String::isNotEmpty)
                .toSet()
    }
}
