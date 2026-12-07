import CoreGraphics

/// Where a reply's code block draws its title bar (the fence's language and Copy) while a block taller than the screen
/// scrolls under the chat's header (#25186): at the line under the header, until the block's bottom edge comes up to
/// the bar, from where the bar leaves with the block. The web does the same (#25133).
///
/// Every value is in the bar's own coordinates, where the bar's top, at rest, is 0: the bar draws `offset(…)` below
/// where it is laid out. Nothing here is measured into state; the chat works it out from the bar's geometry on each
/// frame it moves (`ReplyCodeBlock`), so pinning redraws nothing.
public nonisolated enum CodeBarPin {
    /// How far below its place the bar is drawn.
    /// - Parameters:
    ///   - bar: the bar's height.
    ///   - blockBottom: the block's bottom edge.
    ///   - line: where what the chat shows begins: the top of the area that scrolls, under the header over it.
    public static func offset(bar: CGFloat, blockBottom: CGFloat, line: CGFloat) -> CGFloat {
        let most = blockBottom - bar
        guard most > 0, line > 0 else { return 0 }
        return min(line, most)
    }
}
