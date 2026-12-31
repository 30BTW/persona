import CoreGraphics
import Foundation
import PersonaKit
import PersonaWire
import SwiftUI
import Testing
@testable import Persona

@MainActor
struct ChatAnswerPartsTests {
    /// Purely synthetic ~3,700-byte, 16-newline dense CJK + inline-code bulleted reply that wraps into ~80-100 visual
    /// lines (~2.5-3 iPhone screens).
    static let denseBulletedCJKReply: String = [
        "### 一、样本配置与结构说明",
        "- **读取与缓存边界**：先确认 `sample_manifest.json` 中的字段映射顺序，把重复出现的配置片段合并到只读结构体里，再按 `page_window` 的固定步长做分页预热，避免首屏加载时在主线程反复解析相同内容导致掉帧。",
        "- **列表项折行密度**：每个条目都包含完整的中文说明和若干行内代码标识符，例如 `row_metric_cache`、`layout_anchor_id` 与 `scroll_offset_guard`，这样在手机宽度下会自动折成四到五行，整体高度跨越多屏。",
        "- **状态同步顺序**：本地界面在收到响应后先写入快照索引，再更新视图层的 `visible_span` 标记；如果历史记录页正在后台补齐，必须保持当前阅读位置稳定，不能在拖动过程中突然跳回最底部或出现整块空白。",
        "- **边界回退策略**：当单条回复包含多个小节与连续项目符号时，切分逻辑需要保留原有的标题层级和列表缩进，同时保证代码块 `render_pass_check` 与引用链接在每一段里都能独立解析且样式完全一致。",
        "- **长按与选择兼容**：无论回复被拆成多少个连续气泡段落，长按任意位置都应抬起整条完整回复并支持全文复制、文本选择与翻译切换，底部时间戳和快捷操作栏仍然只显示在最后一段下方。",
        "### 二、滚动过程与可见性检查",
        "- **向上拖动观察点**：从最新回复底部缓慢向下拉动手指查看上方较早内容时，当前可见区域内的列表条目应当持续停留在屏幕上，不能因为虚拟列表重估高度而在松手前或松手后突然整段消失。",
        "- **视口几何对齐**：翻转列表的顶部边距和底部输入区高度变化会直接影响 `content_inset_top` 与 `viewport_bounds`，因此需要在布局稳定后核对首行偏移量，防止旧的估算值把整条回复推到屏幕外。",
        "- **多屏高度估算**：对于只有二十来个换行符但中文字符密度很高的回复，仅靠字节数或原始换行数判断会严重低估真实高度，必须结合折行后的视觉行数 `wrapped_line_estimate` 来决定拆分粒度。",
        "- **极简回复工作行**：开启极简回复模式后，折叠的完成步骤行会紧贴在长回复下方，占据最底部的索引位置；此时上方长回复如果发生回收缺失，自愈检测同样需要覆盖工作行之上的空白区域。",
        "- **历史分页预加载**：如果首屏可见行数较少，刚在最新长回复内部开始向上滑动时不应立即触发历史分页请求 `load_older_page`，以免新加载的旧记录在手指拖动中途触发列表重排。",
        "### 三、回归清单与验收记录",
        "- **浅色与深色外观**：连续气泡段落之间不应出现透明缝隙、双倍内边距或多余圆角，第一段保留顶部圆角，中间段采用直角衔接，最后一段保留底部圆角，整体观感与整块灰底气泡保持一致。",
        "- **停手后恢复稳定**：即使在极端滑动速度下触发一次布局修复，恢复逻辑也应停留在用户松手时的阅读位置附近，不能把画面拉回最底部，也不应在静止状态下反复重建列表。",
        "- **交互回归验证**：完成滚动检查后继续核对附件卡片 `attachment_row`、端口标签、引用回复与问题已读跨度 `question_read_span`，确认拆分后的多段标识映射不会影响任何现有功能。",
        "- **最终状态确认**：以上所有段落均为自动测试构造的通用示例文本，仅用于验证长文本折行与滚动渲染稳定性，不涉及任何真实业务数据，便于定位末尾。"
    ].joined(separator: "\n")

    private func item(_ seq: Int, _ text: String, role: String = "assistant") -> Item {
        Item(id: "\(seq)#0", seq: seq, ts: nil, role: role, kind: .text, text: text, toolUseID: nil, toolName: nil, toolInput: nil,
             isError: nil, image: nil)
    }

    @Test func denseBulletedCJKReplySplitsByVisualHeight() throws {
        let reply = Self.denseBulletedCJKReply
        #expect(reply.utf8.count < 4_500)
        #expect(reply.filter { $0 == "\n" }.count < 20)
        let parts = ChatAnswerParts.split(reply)
        #expect(parts.count >= 3, "expected 3+ parts for ~2.5-3 screen CJK reply, got \(parts.count)")
        #expect(parts.first?.gapKind == .points(0))
        #expect(parts.first?.line == 0)
        // Rejoining the parts must preserve every original line verbatim.
        #expect(parts.map(\.text).joined(separator: "\n") == reply)
        // Cuts between tight bullet items use `.listItem`; cuts before `###` headings use heading3.top (8 pt).
        #expect(parts.dropFirst().contains { $0.gapKind == .listItem || $0.gap == ReplyMetrics.heading3.top })
    }

    @Test func shortReplyStaysWhole() {
        let short = """
        ### Quick summary
        - First short item with `sample_key`.
        - Second short item that easily fits on one screen.
        """
        #expect(ChatAnswerParts.split(short).isEmpty)
        #expect(AnswerPartMemo.parts(short).isEmpty)
    }

    @Test func preservesCodeFencesTablesLinkDefinitionsAndIndentedContinuations() throws {
        var blocks: [String] = []
        for n in 1...6 {
            blocks.append("### Section \(n)")
            blocks.append("""
            - **Item \(n).1**: first line of an item referencing [doc-\(n)] with enough descriptive text to wrap cleanly across multiple lines on a narrow mobile viewport.
              Indented continuation line that must stay attached to item \(n).1 and never start a split part on its own.
            - **Item \(n).2**: second dense item with `sample_token_\(n)` and extra prose to cross the visual-line budget cleanly.
            """)
            blocks.append("""
            ```swift
            // Fence \(n) must never be split even with blank lines inside:

            let value\(n) = \(n)
            ```
            """)
        }
        blocks.append((1...6).map { "[doc-\($0)]: https://example.com/doc-\($0)" }.joined(separator: "\n"))
        let text = blocks.joined(separator: "\n\n")
        let parts = ChatAnswerParts.split(text)
        #expect(parts.count >= 3)
        for part in parts {
            // Every fence opened inside a part is closed inside the same part.
            let fenceCount = part.text.components(separatedBy: "```").count - 1
            #expect(fenceCount.isMultiple(of: 2), "unbalanced code fence in part:\n\(part.text)")
            // Every part carries the reference link definitions.
            #expect(part.text.contains("[doc-1]: https://example.com/doc-1"))
            // No part starts with an indented continuation line.
            let firstLine = part.text.components(separatedBy: "\n").first ?? ""
            #expect(!firstLine.hasPrefix(" "), "part started on indented continuation: \(firstLine)")
        }
    }

    @Test func mixedTightAndLooseBulletListDoesNotSplitMidList() {
        var lines: [String] = []
        for n in 1...14 {
            lines.append("- **Entry \(n)**: synthetic descriptive prose long enough to wrap across several visual lines with `identifier_\(n)` inside.")
            if n == 7 { lines.append("") } // single blank line makes the entire list loose in CommonMark
        }
        let text = lines.joined(separator: "\n")
        #expect(ChatAnswerParts.split(text).isEmpty, "mixed tight/loose list must stay whole to preserve CommonMark tightness")
    }

    @Test func orderedListDoesNotSplitMidList() {
        let text = (1...20).map {
            "\($0). Ordered step \($0) with enough synthetic prose and `step_code_\($0)` to exceed the visual-line threshold across screens."
        }.joined(separator: "\n")
        #expect(ChatAnswerParts.split(text).isEmpty, "ordered list must not split mid-list so numbering stays intact")
    }

    @Test func boxedPartRadiiPaddingAndMinimumHeight() {
        let r = Theme.Radius.bubble
        #expect(AssistantTextPart.boxRadii(index: 0, count: 3) == RectangleCornerRadii(topLeading: r, bottomLeading: 0, bottomTrailing: 0, topTrailing: r))
        #expect(AssistantTextPart.boxRadii(index: 1, count: 3) == RectangleCornerRadii(topLeading: 0, bottomLeading: 0, bottomTrailing: 0, topTrailing: 0))
        #expect(AssistantTextPart.boxRadii(index: 2, count: 3) == RectangleCornerRadii(topLeading: 0, bottomLeading: r, bottomTrailing: r, topTrailing: 0))

        // Boxed slices join flush by cancelling rowSpacing outside while keeping part.gap inside the fill.
        #expect(AssistantTextPart.topPadding(index: 0, gap: 8, rowSpacing: ChatView.rowSpacing, boxed: true) == 0)
        #expect(AssistantTextPart.topPadding(index: 1, gap: 8, rowSpacing: ChatView.rowSpacing, boxed: true) == -ChatView.rowSpacing)
        #expect(AssistantTextPart.topPadding(index: 1, gap: 13, rowSpacing: ChatView.rowSpacing, boxed: true) == -ChatView.rowSpacing)
        #expect(AssistantTextPart.minimumHeight(index: 1, gap: 0, rowSpacing: ChatView.rowSpacing, boxed: true) == Theme.Space.xxs + ChatView.rowSpacing)

        // Unboxed slices adjust rowSpacing directly to part.gap (both standard and reading mode).
        #expect(AssistantTextPart.topPadding(index: 1, gap: 8, rowSpacing: 12, boxed: false) == -4)
        #expect(AssistantTextPart.topPadding(index: 1, gap: 13, rowSpacing: 12, boxed: false) == 1)
        #expect(AssistantTextPart.topPadding(index: 1, gap: 8, rowSpacing: 20, boxed: false) == -12)
    }

    @Test func splitAnswersSkipsSpecialAssistantRowsAndPreservesMetadata() throws {
        let longText = Self.denseBulletedCJKReply
        var normal = ChatLine.row(.assistant(item(2, longText)))
        normal.replyModel = ReplyModel(answered: "sample-model")

        var slice = ChatLine.row(.assistant(item(3, longText)))
        slice.processParentID = "w-1#0"

        var withViewCard = item(4, longText + "\n\n```persona-view\n{\"title\":\"Card\",\"sections\":[]}\n```")
        withViewCard.ts = nil

        let split = ChatLines.splitAnswers([normal, slice, .row(.assistant(withViewCard))])
        let normalParts = split.filter { $0.holds("2#0") }
        #expect(normalParts.count >= 3)
        #expect(normalParts.first?.id == "2#0")
        #expect(normalParts.dropLast().allSatisfy { $0.replyModel == nil })
        #expect(normalParts.last?.replyModel == normal.replyModel)

        // Process slice and inline persona-view card stay unsplit.
        #expect(split.filter { $0.holds("3#0") }.count == 1)
        #expect(split.filter { $0.holds("4#0") }.count == 1)
    }
}
