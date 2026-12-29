import SwiftUI

/// Corner radii (`--radius-*`).
public struct BUIRadii: Sendable {
    /// 4 — small tags and checkboxes.
    public var small: CGFloat
    /// 6 — chips.
    public var chip: CGFloat
    /// 8 — buttons, inputs, rows.
    public var control: CGFloat
    /// 10 — cards.
    public var card: CGFloat
    /// 14 — windows and large panels.
    public var window: CGFloat

    public init(small: CGFloat = 4, chip: CGFloat = 6, control: CGFloat = 8, card: CGFloat = 10, window: CGFloat = 14) {
        self.small = small
        self.chip = chip
        self.control = control
        self.card = card
        self.window = window
    }

    public static let standard = BUIRadii()
}
