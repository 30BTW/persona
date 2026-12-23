import Foundation
import Testing
@testable import Persona

@MainActor @Suite(.serialized)
struct LiveConnectionDeviceRelayTests {
    final class Socket: LocalSocket {
        var deliver: ((Data) -> Void)?

        func open(deliver: @escaping (Data) -> Void) {
            self.deliver = deliver
        }

        func receive(_ message: [String: Any]) {}

        func close() {
            deliver = nil
        }

        func emit(_ data: Data) {
            deliver?(data)
        }
    }

    @Test func realCallAndCancelJSONFramesReachTheRelayHandler() throws {
        let socket = Socket()
        let live = LiveConnection()
        live.makeLocalForTests = { socket }
        var received: [Data] = []
        live.onDeviceRelayFrame = { received.append($0) }
        live.connect(.demo)
        defer { live.disconnect() }

        socket.emit(try relayCallData("call-live-1"))
        socket.emit(try relayCancelData("call-live-1"))

        #expect(received.count == 2)
        let types = try received.map { try DeviceRelayJSON.parseObject($0)["type"]?.string }
        #expect(types == ["device_relay_call", "device_relay_cancel"])
    }
}
