import CryptoKit
import Foundation
import PersonaWire
import Testing
import WebKit
@testable import Persona

@Suite(.serialized, .timeLimit(.minutes(1))) @MainActor
struct WebBundleTests {
    private let owner = "/api/v1/extensions/books/-/web-bundles/list"
    private let runtime = "/api/v1/extensions/books/web-bundles/list"
    private let route = WebBundleRoute(owner: "books", page: "list", fallback: "native")

    private func client(_ hub: FakeHub) -> WebBundleClient {
        var api = hub.client.manager("library")
        api.extensionsAPI = true
        return WebBundleClient(api: api, route: route)
    }

    private func fixture(_ hub: FakeHub, html: String = "<p>Local</p>", pending: Bool = false,
                         tier: String = "privileged", tamper: Bool = false) throws -> WebBundleSession {
        let scripts = ["js/main.mjs": "import {value} from './value.js'; window.moduleValue = value",
                       "js/value.js": "export const value = 42", "plain.js": "window.classic = true"]
        let styles = ["theme.css": "body { --test: loaded }"]
        let json = #"{"n":17}"#
        let image = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jRZkAAAAASUVORK5CYII="
        var files = scripts.merging(styles) { left, _ in left }.mapValues { Data($0.utf8) }
        files["index.html"] = Data(html.utf8)
        files["data.json"] = Data(json.utf8)
        files["pixel.png"] = Data(base64Encoded: image)
        let manifest = files.map { path, bytes in
            ExtensionWebBundleFile(path: path, sha256: SHA256.hash(data: bytes).map { String(format: "%02x", $0) }.joined(),
                                   bytes: Int64(bytes.count))
        }
        let fileJSON = String(decoding: try JSON.encoder.encode(manifest), as: UTF8.self)
        func status(_ enabled: Bool) -> String {
            """
            {"identity":{"extension_id":"books","page_id":"list","manager":"library"},
             "publisher":"Example","provenance":"third_party_signed","tier":"\(tier)","entry":"index.html",
             "digest":"digest","page_revision":"rev","activation_id":"activation","backend_artifact_digest":"backend",
             "state":"\(enabled ? "enabled" : "reviewed_pending_owner")","files":\(fileJSON),
             "grant":{"id":"grant","digest":"digest","page_revision":"rev","granted_at":"2026-01-01T00:00:00Z"},
             "allowed_queries":["read"],"action_contract":{"allowed_actions":["write","erase","quick"],
             "confirm_actions":["write"],"destructive_actions":["erase"]}}
            """
        }
        hub.on("GET", owner, json: status(!pending))
        hub.on("POST", owner + "/authorize", json: status(true))
        hub.on("POST", owner + "/revoke", json: status(false))
        let payload: [String: Any] = [
            "digest": "digest", "revision": "rev", "entry": "index.html", "html": tamper ? html.replacingOccurrences(of: "Local", with: "Other") : html,
            "resources": ["scripts": scripts, "styles": styles],
            "assets": ["data.json": "data:application/json;base64," + Data(json.utf8).base64EncodedString(),
                       "pixel.png": "data:image/png;base64," + image]
        ]
        let data = try JSONSerialization.data(withJSONObject: payload)
        hub.on("GET", runtime + "/payload") { _ in data }
        hub.on("POST", runtime + "/queries/read", json: #"{"data":{"count":2}}"#)
        for name in ["write", "erase", "quick"] {
            hub.on("POST", runtime + "/actions/" + name, json: #"{"data":{"ok":true},"state":"saved"}"#)
        }
        return WebBundleSession(client: client(hub), theme: .current(for: .light))
    }

    private func until(_ predicate: () -> Bool) async throws {
        for _ in 0..<200 {
            if predicate() { return }
            try await Task.sleep(for: .milliseconds(25))
        }
        throw URLError(.timedOut)
    }

    private func loaded(_ page: WebBundleSession) async throws -> WKWebView {
        try await until { page.web != nil || page.phase == .failed }
        let web = try #require(page.web)
        for _ in 0..<200 {
            if web.url?.scheme == "persona-sealed", !web.isLoading,
               try await web.evaluateJavaScript("document.readyState") as? String == "complete" { return web }
            try await Task.sleep(for: .milliseconds(25))
        }
        throw URLError(.timedOut)
    }

    @Test func onlyCurrentVerifiedCatalogNegotiatesAndRoutesFullPages() async throws {
        let hub = FakeHub()
        let path = "/api/v1/extensions/-/ui"
        hub.on("GET", path, json: """
        {"ui":[{"extension":"books","id":"list","placement":"extension_page",
        "web_bundle":{"tier":"privileged","entry":"index.html"},"fallback_ui":"native"}]}
        """)
        let api = client(hub).api
        let slots = ExtensionSlots(deps: .init(api: { api }), features: { ["extension_ui_slots"] })
        await slots.reload()
        #expect(hub.requests.first?.headers["X-Persona-UI-Capabilities"] == "web_bundle")
        #expect(slots.webPage(owner: "books", ui: "list", group: api.group, manager: "library") == route)
        #expect(slots.webPage(owner: "books", ui: "list", group: api.group, manager: "other") == nil)
        #expect(slots.pages.isEmpty)
        let detail = #"{"id":"books","name":"Books","kind":"tools","status":"running"}"#
        hub.on("GET", "/api/v1/extensions/books/-/", json: detail)
        hub.on("PUT", "/api/v1/extensions/books/-/enabled", json: detail)
        _ = try await api.plugin("books")
        _ = try await api.setExtension("books", enabled: true)
        #expect(hub.requests.allSatisfy { $0.headers["X-Persona-UI-Capabilities"] == "web_bundle" })
        hub.on("GET", "/api/v1/plugins/-/ui", json: #"{"ui":[]}"#)
        _ = try await hub.client.pluginUI(placement: nil)
        #expect(hub.requests.last?.headers["X-Persona-UI-Capabilities"] == nil)
    }

    @Test func consentPrecedesFilesAndRevokeDestroysTheBrowser() async throws {
        let hub = FakeHub()
        let page = try fixture(hub, pending: true)
        defer { page.close() }
        page.open()
        try await until { page.phase == .consent }
        #expect(page.web == nil && hub.requests.count == 1)
        page.open(.authorize)
        try await until { page.phase == .running }
        let authorization = try #require(hub.sent("POST", owner + "/authorize").first?.body)
        #expect(try JSON.decoder.decode(JSONValue.self, from: authorization) ==
                .object(["digest": .string("digest"), "page_revision": .string("rev")]))
        #expect(hub.sent("GET", runtime + "/payload").first?.query == ["digest": "digest"])
        #expect(hub.requests.allSatisfy { $0.headers["Cache-Control"] == "no-store" &&
            $0.headers[APIClient.managerHeader] == "library" && $0.headers["X-Persona-Web-Bundle-Owner-Proof"] == nil })
        page.open(.revoke)
        #expect(page.web == nil)
        try await until { page.phase == .consent }
        #expect(hub.sent("POST", owner + "/revoke").count == 1)
        page.standardView()
        #expect(page.phase == .standard("native"))
    }

    @Test func mismatchedSealNeverRuns() async throws {
        let page = try fixture(FakeHub(), tamper: true)
        page.open()
        try await until { page.phase == .failed }
        #expect(page.web == nil)
    }

    @Test func isolatedBridgeResolvesSealedModulesQueriesAndThemeInPlace() async throws {
        let hub = FakeHub()
        let page = try fixture(hub, html: """
        <!doctype html><link rel="stylesheet" href="theme.css">
        <script src="plain.js"></script><script type="module" src="js/main.mjs"></script>
        <img id="pixel" src="pixel.png"><button onclick="persona.ui.action('quick').catch(()=>{})">Go</button>
        <script>
        persona.events.subscribe("ui.invalidate", event => window.invalidated = event.topic === "ui.invalidate");
        persona.theme.subscribe(t => window.changed = t.dark && t.vars["--p-page"] ===
          document.documentElement.style.getPropertyValue("--p-page"));
        </script>
        """)
        defer { page.close() }
        page.open()
        let web = try await loaded(page)
        #expect(!web.configuration.websiteDataStore.isPersistent)
        let check = try await web.evaluateJavaScript("""
        [window.classic, window.moduleValue, getComputedStyle(document.body).getPropertyValue('--test').trim(),
          pixel.naturalWidth, Object.isFrozen(persona), Object.isFrozen(persona.ui), Object.keys(persona.theme.vars).length,
          typeof persona.reply, typeof persona.open, typeof persona.host, typeof window.webkit?.messageHandlers?.extensionUI].join('|')
        """)
        #expect(check as? String == "true|42|loaded|1|true|true|25|undefined|undefined|undefined|undefined")
        let data = try await web.callAsyncJavaScript("""
        document.querySelector('button').click();
        const copy = await persona.copy('test').catch(()=>false);
        const read = await persona.ui.query('read', {a:[1,true]});
        const asset = await (await fetch('./data.json')).json();
        return [copy, read.count, asset.n].join('|')
        """, arguments: [:], in: nil, contentWorld: .page)
        #expect(data as? String == "false|2|17")
        #expect(hub.sent("POST", runtime + "/actions/quick").isEmpty)
        let body = try #require(hub.sent("POST", runtime + "/queries/read").first?.body)
        let query = try JSON.decoder.decode(JSONValue.self, from: body)
        #expect(query["grant_id"]?.string == "grant" && query["activation_id"]?.string == "activation")
        #expect(query["page_revision"]?.string == "rev" && query["backend_artifact_digest"]?.string == "backend")
        #expect(query["params"]?["a"] == .array([.number(1), .bool(true)]))
        #expect(query["confirmed"] == nil && query["user_gesture"] == nil)
        page.syncTheme(.current(for: .dark))
        page.receive(.extensionInvalidate(extension: "books", id: "list"))
        #expect(try await web.evaluateJavaScript("window.changed && window.invalidated && window.moduleValue===42") as? Bool == true)
    }

    @Test func noOutboundLoadsNavigationPopupsOrFiles() async throws {
        let server = try AssistantHTMLSecurityTests.LocalHTTPServer()
        defer { server.stop() }
        let port = try await server.start()
        let base = "http://127.0.0.1:\(port)"
        let control = WKWebView()
        control.load(URLRequest(url: try #require(URL(string: base + "/control"))))
        try await until { !server.requests.isEmpty }
        control.stopLoading()
        let baseline = server.connections
        let local = try #require(Bundle.main.url(forResource: "Info", withExtension: "plist"))
        let page = try fixture(FakeHub(), html: """
        <img src="\(base)/image"><script src="\(base)/script"></script>
        <iframe src="\(base)/frame"></iframe>
        <script>fetch('\(base)/read').catch(()=>{}); navigator.sendBeacon('\(base)/beacon','x');
        window.popup = !!open('\(base)/popup','_blank');
        window.file = false; fetch('\(local.absoluteString)').then(()=>window.file=true).catch(()=>{});
        </script>
        """)
        defer { page.close() }
        page.open()
        let web = try await loaded(page)
        _ = try await web.evaluateJavaScript("location.href='\(base)/navigation'")
        try await Task.sleep(for: .milliseconds(500))
        #expect(try await web.evaluateJavaScript("!window.popup && !window.file && location.protocol==='persona-sealed:'") as? Bool == true)
        #expect(server.connections == baseline)
    }

    @Test func confirmedActionsBindTheGrantAndPendingWorkDiesWithIt() async throws {
        let hub = FakeHub()
        let page = try fixture(hub)
        defer { page.close() }
        page.open()
        try await until { page.phase == .running }
        func send(_ name: String, gesture: Bool = true) {
            page.handle("""
            {"gesture":\(gesture),"request":{"kind":"action","name":"\(name)","params":{"n":3}}}
            """) { _, _ in }
        }
        send("erase", gesture: false)
        send("forged")
        send("write")
        try await until { page.confirmation != nil }
        let prompt = try #require(page.confirmation)
        #expect(!prompt.destructive && prompt.name == "write")
        #expect(hub.requests.count == 2)
        page.answer(prompt, allow: true)
        try await until { !hub.sent("POST", runtime + "/actions/write").isEmpty }
        let body = try #require(hub.sent("POST", runtime + "/actions/write").first?.body)
        let action = try JSON.decoder.decode(JSONValue.self, from: body)
        #expect(action["confirmed"] == .bool(true) && action["user_gesture"] == .bool(true))
        #expect(action["grant_id"]?.string == "grant" && action["params"]?["n"] == .number(3))
        send("erase")
        try await until { page.confirmation != nil }
        let second = try #require(page.confirmation)
        #expect(second.destructive)
        page.receive(.webBundleRevoked(grant: "old", manager: "library"))
        #expect(page.web != nil)
        let event = try #require(ServerEvent.decode(Data(
            #"{"type":"extensions.web_bundle_grant_revoked","manager":"library","grant_id":"grant"}"#.utf8)))
        page.receive(event)
        page.answer(second, allow: true)
        #expect(page.web == nil && page.confirmation == nil)
        #expect(hub.sent("POST", runtime + "/actions/erase").isEmpty)
    }

    @Test func staticPagesCannotUseBackendEvenWithDeclaredNames() async throws {
        let hub = FakeHub()
        let page = try fixture(hub, tier: "static")
        defer { page.close() }
        page.open()
        try await until { page.phase == .running }
        var denials = 0
        for request in [#"{"kind":"query","name":"read"}"#, #"{"kind":"action","name":"quick"}"#,
                        #"{"kind":"copy","text":"test","seconds":1}"#] {
            page.handle(#"{"gesture":true,"request":\#(request)}"#) { _, error in
                if error != nil { denials += 1 }
            }
        }
        try await until { denials == 3 }
        #expect(hub.requests.count == 2)
        #expect(page.confirmation == nil)
    }

    @Test func closingDuringPayloadFetchCancelsTheRequest() async throws {
        let hub = FakeHub()
        let page = try fixture(hub)
        var cancelled = false
        hub.onAsync("GET", runtime + "/payload") { _ in
            defer { cancelled = Task.isCancelled }
            try await Task.sleep(for: .seconds(15))
            return Data()
        }
        page.open()
        try await until { hub.requests.count == 2 }
        page.close()
        try await until { cancelled }
        #expect(page.web == nil && page.status == nil)
    }

    @Test func uninstallCancelsLiveReads() async throws {
        let hub = FakeHub()
        let page = try fixture(hub)
        var cancelled = false
        hub.onAsync("POST", runtime + "/queries/read") { _ in
            defer { cancelled = Task.isCancelled }
            try await Task.sleep(for: .seconds(15))
            return Data()
        }
        page.open()
        try await until { page.phase == .running }
        page.handle(#"{"gesture":false,"request":{"kind":"query","name":"read"}}"#) { _, _ in }
        try await until { hub.requests.count == 3 }
        page.receive(.extensionOperation(.init(id: "op", kind: .uninstall, extensionID: "books", state: .succeeded),
                                         manager: "library"))
        try await until { cancelled }
        #expect(page.web == nil)
    }
}
