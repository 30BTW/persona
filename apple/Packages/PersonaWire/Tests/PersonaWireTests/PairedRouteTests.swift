import Foundation
import Testing
@testable import PersonaWire

@Suite struct PairedRouteTests {
    @Test(arguments: [true, false])
    func sameOriginIsolatedAcrossReconnects(reverse: Bool) throws {
        let origin = try #require(URL(string: "http://127.0.0.1:9000/"))
        let first = UUID().uuidString
        let second = UUID().uuidString
        let a = try #require(URL(string: "http://127.0.0.1:51001"))
        let b = try #require(URL(string: "http://127.0.0.1:51002"))
        let replacement = try #require(URL(string: "http://127.0.0.1:51003"))
        let http = try #require(URL(string: "http://127.0.0.1:9000/api/v1/sessions?limit=1"))
        let ws = try #require(URL(string: "ws://127.0.0.1:9000/api/v1/ws"))
        defer {
            HubTransport.route(origin, via: nil, pairing: first)
            HubTransport.route(origin, via: nil, pairing: second)
        }
        for (id, url) in reverse ? [(first, a), (second, b)] : [(second, b), (first, a)] {
            HubTransport.route(origin, via: url, pairing: id)
        }
        #expect(HubTransport.resolve(http, hub: origin, pairing: first).absoluteString == "http://127.0.0.1:51001/api/v1/sessions?limit=1")
        #expect(HubTransport.resolve(ws, hub: origin, pairing: second).absoluteString == "ws://127.0.0.1:51002/api/v1/ws")
        #expect(HubTransport.via(origin, pairing: UUID().uuidString) == nil)
        let since = HubTransport.since(origin, pairing: second)
        #expect(since != nil)
        HubTransport.route(origin, via: replacement, pairing: first)
        HubTransport.unroute(origin, from: a, pairing: first)
        #expect(HubTransport.via(origin, pairing: first) == replacement)
        HubTransport.unroute(origin, from: replacement, pairing: first)
        #expect(HubTransport.via(origin, pairing: first) == nil)
        #expect(HubTransport.since(origin, pairing: first) == nil)
        #expect(HubTransport.via(origin, pairing: second) == b)
        #expect(HubTransport.since(origin, pairing: second) == since)
    }
}
