import Testing
@testable import PersonaClientInfo

struct AppVersionTests {
    @Test func readsTheBundleVersionAndBuild() {
        let app = AppVersion(info: ["CFBundleShortVersionString": "1.4.0", "CFBundleVersion": "52"])
        #expect(app.version == "1.4.0" && app.build == "52")
        #if DEBUG
        #expect(app.channel == "debug")
        #else
        #expect(app.channel == "release")
        #endif
        let none = AppVersion(info: [:])
        #expect(none.version.isEmpty && none.build.isEmpty)
    }
}
