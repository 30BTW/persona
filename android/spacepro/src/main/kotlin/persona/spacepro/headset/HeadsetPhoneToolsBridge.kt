package persona.spacepro.headset

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.flow.collect
import persona.core.contracts.api.PhoneToolCall
import persona.core.contracts.api.PhoneToolResult
import persona.core.contracts.api.PhoneToolSpec
import persona.core.contracts.api.PhoneToolsTransport

/**
 * Bridges the headset's local action registry to the hub phone-tools protocol.
 *
 * Every tool name uses the `phone_headset_` prefix so the hub never merges a headset tool with a same-named phone
 * tool and routes it to the iPhone. The master switch and every per-tool switch start off; only enabled tools are
 * announced in `register_phone`, and calls to a switched-off tool are refused without touching the device.
 */
internal class HeadsetPhoneToolsBridge(
    private val registry: HeadsetLocalActionRegistry,
    private val transport: PhoneToolsTransport,
    initialSwitches: HeadsetToolSwitches = HeadsetToolSwitches(),
) {
    init {
        require(registry.allSpecs.all { it.name.startsWith(HeadsetPhoneTool.PREFIX) }) {
            "Every headset tool name must start with ${HeadsetPhoneTool.PREFIX}"
        }
    }

    @Volatile
    var switches: HeadsetToolSwitches = initialSwitches
        private set

    fun setMasterEnabled(enabled: Boolean): HeadsetToolSwitches {
        switches = switches.withMaster(enabled)
        return switches
    }

    fun setToolEnabled(tool: HeadsetPhoneTool, enabled: Boolean): HeadsetToolSwitches {
        switches = switches.withTool(tool, enabled)
        return switches
    }

    fun enabledSpecs(): List<PhoneToolSpec> = registry.specsFor(switches)

    fun register(deviceId: String, deviceName: String, simulator: Boolean = false): Boolean =
        transport.register(
            deviceId = deviceId,
            deviceName = deviceName,
            simulator = simulator,
            tools = enabledSpecs(),
        )

    suspend fun handleCall(call: PhoneToolCall): PhoneToolResult {
        val result = try {
            val tool = HeadsetPhoneTool.fromWire(call.name)
            when {
                tool == null -> PhoneToolResult.text("Unknown headset tool: ${call.name}", true)
                !switches.isEnabled(tool) -> PhoneToolResult.text(
                    "The headset tool ${call.name} is switched off. Ask the user to enable it on the headset first.",
                    true,
                )
                else -> registry.executeTool(tool, call.args).toPhoneToolResult()
            }
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (failure: Exception) {
            PhoneToolResult.text(
                "Headset tool failed: ${failure.message ?: failure.javaClass.simpleName}",
                true,
            )
        }
        transport.result(call.callId, result)
        return result
    }

    /** Collects calls from the transport and answers each one until the transport closes. */
    suspend fun serveCalls() {
        transport.calls.collect { call -> handleCall(call) }
    }
}
