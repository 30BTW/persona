#if canImport(UIKit)
import SwiftUI
import UIKit

/// UIKit navigation-bar hide bridge for SwiftUI roots where UIKit can leave `UINavigationController`'s bar visible
/// after interactive pops (e.g. popping from a pushed page with open search) or root swaps inside `NavigationSplitView`,
/// despite `.toolbarVisibility(.hidden, for: .navigationBar)`.
struct HiddenNavBarBridge: UIViewRepresentable {
    /// Whether this bridge should schedule hide passes on update.
    var active: Bool = true
    /// Delays (in seconds) at which to re-verify and collapse the navigation bar after transitions settle.
    var delays: [TimeInterval] = HiddenNavBarBridge.rootDelays
    /// When `true`, only hides while `navigationController.viewControllers.count == 1` (root stack page).
    var requireSingleViewController: Bool = true
    /// Live guard evaluated immediately before hiding (for example, verifying another sidebar root has not replaced
    /// the conversation in the same stack).
    var canHide: () -> Bool = { true }

    nonisolated static let rootDelays: [TimeInterval] = [0.0, 0.4, 0.9]
    nonisolated static let chatDelays: [TimeInterval] = [0.0, 0.25, 0.6]

    /// Pure decision helper matching the live hide guard (used by unit tests).
    nonisolated static func shouldHideNavigationBar(
        isLive: Bool,
        hasWindow: Bool,
        canHide: Bool,
        requireSingleViewController: Bool,
        viewControllerCount: Int,
        isNavigationBarHidden: Bool
    ) -> Bool {
        guard isLive, hasWindow, canHide else { return false }
        if requireSingleViewController && viewControllerCount != 1 { return false }
        return !isNavigationBarHidden
    }

    final class Coordinator {
        var live = true
        var canHide: () -> Bool = { true }
    }

    func makeCoordinator() -> Coordinator { Coordinator() }

    func makeUIView(context: Context) -> UIView {
        let view = UIView()
        view.isUserInteractionEnabled = false
        return view
    }

    static func dismantleUIView(_ view: UIView, coordinator: Coordinator) {
        coordinator.live = false
    }

    func updateUIView(_ view: UIView, context: Context) {
        let coordinator = context.coordinator
        coordinator.canHide = canHide
        guard active else { return }
        let requireRoot = requireSingleViewController
        for delay in delays {
            DispatchQueue.main.asyncAfter(deadline: .now() + delay) { [weak view] in
                guard coordinator.live, view?.window != nil, coordinator.canHide() else { return }
                var responder: UIResponder? = view
                while let next = responder?.next, !(next is UIViewController) { responder = next }
                guard let nav = (responder?.next as? UIViewController)?.navigationController,
                      Self.shouldHideNavigationBar(
                          isLive: coordinator.live,
                          hasWindow: view?.window != nil,
                          canHide: true,
                          requireSingleViewController: requireRoot,
                          viewControllerCount: nav.viewControllers.count,
                          isNavigationBarHidden: nav.isNavigationBarHidden
                      ) else { return }
                nav.setNavigationBarHidden(true, animated: false)
            }
        }
    }
}
#endif
