import CoreGraphics
import Testing
@testable import Persona

/// The Assistant's bar beside the status bar on the open iPhone Duo upright (#7682, `StatusBarRow`). The Duo's numbers are
/// those UIKit gave on its simulator (iOS 27.3), as examples: the app takes the region from UIKit.
struct StatusBarRowTests {
    private func fit(_ bar: CGRect, width: CGFloat = 669, safeTop: CGFloat = 82, rightToLeft: Bool = false) -> StatusBarRow {
        .fit(bar: bar, pageWidth: width, safeTop: safeTop, rowHeight: 44, topInset: 2, rightToLeft: rightToLeft)
    }

    /// The region is in the status bar's row, short of the clock: the bar's buttons are centred on it.
    @Test func theBarMovesUpBesideTheStatusBar() {
        let row = fit(CGRect(x: 16, y: 26, width: 509, height: 44))
        #expect(row == StatusBarRow(lift: 58, leading: 16, trailing: 144))
        #expect(82 - row.lift + 2 + 22 == 48, "the buttons' centre is the region's")
    }

    @Test func theEndsFollowTheLayoutDirection() {
        let row = fit(CGRect(x: 16, y: 26, width: 509, height: 44), rightToLeft: true)
        #expect(row.leading == 144 && row.trailing == 16)
    }

    /// Bars under the status bar (other iPhones, the iPad), and no safe area at the top (bars down the side).
    @Test func nothingMovesWhereTheSystemsBarIsUnderTheStatusBar() {
        #expect(fit(CGRect(x: 16, y: 62, width: 370, height: 44), width: 402, safeTop: 62) == .none)
        #expect(fit(CGRect(x: 0, y: 82, width: 669, height: 44)) == .none)
        #expect(fit(CGRect(x: 16, y: 26, width: 851, height: 44), width: 951, safeTop: 0) == .none)
    }

    /// Not laid out yet, or a region the bar cannot stand in.
    @Test func anUnusableRegionMovesNothing() {
        #expect(fit(.zero) == .none)
        #expect(fit(CGRect(x: 0, y: 0, width: 500, height: 20)) == .none, "the row would start above the screen")
        #expect(fit(CGRect(x: 300, y: 26, width: 509, height: 44)) == .none, "past the page's edge")
    }

    /// The bar never moves up past the screen's top.
    @Test(arguments: [24, 26, 40, 60, 81] as [CGFloat])
    func theLiftStaysWithinTheSafeArea(y: CGFloat) {
        let row = fit(CGRect(x: 16, y: y, width: 509, height: 44))
        #expect(row.lift >= 0 && row.lift <= 82)
    }
}
