import SwiftUI

/// Wraps children into left-to-right (or trailing-aligned) rows while constraining every child to the container's
/// maximum width so narrow columns (such as 302 pt iPhone Duo split panes) never overflow.
struct FlowLayoutRow: Layout {
    var spacing: CGFloat = Theme.Space.sm
    var lineSpacing: CGFloat? = nil
    /// Aligns each wrapped row to the trailing edge (e.g. reaction chips under outgoing chat bubbles).
    var trailing: Bool = false

    private var resolvedLineSpacing: CGFloat { lineSpacing ?? spacing }

    nonisolated struct Placement: Equatable, Sendable {
        let origin: CGPoint
        let size: CGSize
    }

    nonisolated struct Arrangement: Equatable, Sendable {
        let size: CGSize
        let placements: [Placement]
    }

    /// Pure row-wrapping geometry helper for deterministic layout verification and narrow-column clamping tests.
    nonisolated static func arrange(
        itemSizes: [CGSize],
        maxWidth: CGFloat,
        spacing: CGFloat,
        lineSpacing: CGFloat,
        trailing: Bool = false
    ) -> Arrangement {
        let limit = maxWidth.isFinite ? max(maxWidth, 0) : .greatestFiniteMagnitude
        var lines: [(items: [CGSize], width: CGFloat, height: CGFloat)] = []
        var x: CGFloat = 0

        for raw in itemSizes {
            let clamped = CGSize(width: min(max(raw.width, 0), limit), height: max(raw.height, 0))
            if lines.isEmpty || (x > 0 && x + clamped.width > limit) {
                lines.append(([], 0, 0))
                x = 0
            }
            let idx = lines.count - 1
            lines[idx].items.append(clamped)
            lines[idx].width = x + clamped.width
            lines[idx].height = max(lines[idx].height, clamped.height)
            x += clamped.width + spacing
        }

        let widest = lines.map(\.width).max() ?? 0
        let containerWidth: CGFloat
        if trailing, limit.isFinite {
            containerWidth = limit
        } else {
            containerWidth = min(widest, limit)
        }

        var placements: [Placement] = []
        placements.reserveCapacity(itemSizes.count)
        var y: CGFloat = 0
        for (lineIndex, line) in lines.enumerated() {
            if lineIndex > 0 { y += lineSpacing }
            var cursor = trailing ? max(0, containerWidth - min(line.width, containerWidth)) : 0
            for item in line.items {
                placements.append(Placement(origin: CGPoint(x: cursor, y: y), size: item))
                cursor += item.width + spacing
            }
            y += line.height
        }

        return Arrangement(size: CGSize(width: containerWidth, height: y), placements: placements)
    }

    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) -> CGSize {
        let limit = proposal.width.flatMap { $0.isFinite ? max($0, 0) : nil } ?? .greatestFiniteMagnitude
        let sizes = subviews.map { Self.measuredSize($0, within: limit) }
        return Self.arrange(
            itemSizes: sizes,
            maxWidth: limit,
            spacing: spacing,
            lineSpacing: resolvedLineSpacing,
            trailing: trailing
        ).size
    }

    func placeSubviews(in bounds: CGRect, proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) {
        let limit = max(bounds.width, 0)
        let sizes = subviews.map { Self.measuredSize($0, within: limit) }
        let arranged = Self.arrange(
            itemSizes: sizes,
            maxWidth: limit,
            spacing: spacing,
            lineSpacing: resolvedLineSpacing,
            trailing: trailing
        )
        for (subview, placement) in zip(subviews, arranged.placements) {
            subview.place(
                at: CGPoint(x: bounds.minX + placement.origin.x, y: bounds.minY + placement.origin.y),
                anchor: .topLeading,
                proposal: ProposedViewSize(placement.size)
            )
        }
    }

    /// Ideal size when it fits inside `width`, otherwise re-proposed at `width` and clamped so no child can overflow.
    private static func measuredSize(_ subview: LayoutSubview, within width: CGFloat) -> CGSize {
        let ideal = subview.sizeThatFits(.unspecified)
        guard width.isFinite else { return ideal }
        if ideal.width <= width { return ideal }
        let constrained = subview.sizeThatFits(ProposedViewSize(width: width, height: nil))
        return CGSize(width: min(constrained.width, width), height: constrained.height)
    }
}
