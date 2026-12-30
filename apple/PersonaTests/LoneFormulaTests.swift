import Foundation
import MarkdownUI
import PersonaKit
import SwiftUI
import Testing
import UIKit
@testable import Persona

/// A table cell that holds nothing but a formula (#42524): MarkdownUI asks the image provider for it, which knew web pictures
/// only and left the cell empty.
@MainActor
@Suite(.serialized, .timeLimit(.minutes(1)))
struct LoneFormulaTests {
    private func size(_ view: some View) -> CGSize {
        let host = UIHostingController(rootView: view)
        return host.sizeThatFits(in: CGSize(width: 300, height: 300))
    }

    private func formula(_ tex: String) throws -> URL { try #require(URL(string: MathMarkdown.url(tex))) }

    /// The chat's provider and the one of Markdown files: the source at once, then the drawing.
    @Test func neitherProviderLeavesItEmpty() async throws {
        let tex = "x^2 + \\text{\(UUID().uuidString.prefix(4))}" // drawn by no test before
        let url = try formula(tex)
        for view in [AnyView(WebMarkdownImages().makeImage(url: url)), AnyView(MachineImageProvider(load: { _ in nil }).makeImage(url: url))] {
            let shown = size(view)
            #expect(shown.width > 10 && shown.height > 10, "\(shown): nothing is there while it is not drawn")
        }
        let drawn = try await MarkdownRenderer.shared.image(.inlineMath, tex, dark: false, points: RenderedText.points)
        let shown = size(WebMarkdownImages().makeImage(url: url))
        #expect(abs(shown.width - drawn.size.width) <= 1, "\(shown) for a drawing of \(drawn.size)")
    }

    @Test func oneThatCannotBeReadShowsItsSource() async throws {
        let tex = "\\frac{a}{", url = try formula(tex)
        await #expect(throws: (any Error).self) { try await MarkdownRenderer.shared.image(.inlineMath, tex, dark: false, points: RenderedText.points) }
        let source = size(Text(tex).font(Theme.Font.code)), shown = size(WebMarkdownImages().makeImage(url: url))
        #expect(abs(shown.width - source.width) <= 1 && shown.height > 10)
    }

    /// Wider than its column, it gets smaller rather than run over the words beside it.
    @Test func oneWiderThanItsColumnGetsSmaller() async throws {
        let wide = "a_1 + a_2 + a_3 + a_4 + a_5 + a_6", url = try formula(wide)
        let drawn = try await MarkdownRenderer.shared.image(.inlineMath, wide, dark: false, points: RenderedText.points)
        func height(in width: CGFloat) -> CGFloat { size(WebMarkdownImages().makeImage(url: url).frame(width: width)).height }
        #expect(abs(height(in: drawn.size.width * 0.85) - drawn.size.height * 0.8) <= 1, "smaller where a little is missing")
        #expect(height(in: drawn.size.width * 0.3) > drawn.size.height * 1.5, "its source over several lines where it would be too small")
    }

    /// Two formula cells make their column as wide as the wider formula.
    @Test func aTableIsAsWideAsItsFormulas() async throws {
        let wide = "a_1 + a_2 + a_3 + a_4 + a_5"
        let drawn = try await MarkdownRenderer.shared.image(.inlineMath, wide, dark: false, points: RenderedText.points)
        func table(_ cell: String) -> CGSize {
            size(Markdown(MarkdownContent(MathMarkdown.rewrite("| a | b |\n|---|---|\n| 1 | \(cell) |"))).markdownTheme(.basic)
                .markdownImageProvider(WebMarkdownImages()).markdownInlineImageProvider(MathInlineImages()))
        }
        #expect(table("$\(wide)$").width - table("i").width > drawn.size.width - 20)
    }
}
