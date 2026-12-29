import PersonaClientInfo
#if os(iOS)
import UIKit
#endif

/// Keep the device idiom and the hub's hello payload out of the headless package.
extension AppVersion {
    /// The system's name; on an iPad "iPadOS", which tells the hub an iPad from an iPhone.
    @MainActor static var systemName: String {
        #if os(watchOS)
        "watchOS"
        #elseif os(visionOS)
        "visionOS"
        #elseif os(iOS)
        UIDevice.current.userInterfaceIdiom == .pad ? "iPadOS" : "iOS"
        #endif
    }

    /// `client_hello`'s `os`.
    @MainActor static var helloOS: [String: Any] { ["name": systemName, "version": systemVersion] }
}
