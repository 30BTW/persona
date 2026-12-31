import XCTest

/// Verifies that a multi-screen boxed Assistant reply (~3,600 UTF-8 bytes, ~20 newlines, dense wrapped CJK + inline
/// code bullet lists) stays visible throughout upward drags toward older history and after settling, both in the
/// standard Assistant layout and with Minimal Replies enabled (#29194).
///   PORT=18941 MOCK_LONG_ASSISTANT=1 MOCK_TASKS=1 MOCK_ASSISTANT_RUN=1 MOCK_ASSISTANT_RUN_STEPS=0 MOCK_TOOL_TURN=1 \
///     python3 scripts/mock/mock_hub.py &
///   TEST_RUNNER_PERSONA_MOCK_HUB=http://127.0.0.1:18941 xcodebuild test … -only-testing:PersonaUITests/AssistantLongReplyScrollTests
final class AssistantLongReplyScrollTests: XCTestCase {
    private var hub = ""
    private let mainAssistant = "server/b2e4d6f8-0000-4000-8000-000000000001"
    private let idleAssistant = "server/b2e4d6f8-0000-4000-8000-000000000004"
    private let headMarker = "开头汇总标记"
    private let midMarker = "中段汇总标记"
    private let tailMarker = "结尾汇总标记"

    override func setUpWithError() throws {
        continueAfterFailure = false
        guard let h = ProcessInfo.processInfo.environment["PERSONA_MOCK_HUB"] else {
            throw XCTSkip("needs scripts/mock/mock_hub.py with MOCK_LONG_ASSISTANT=1 MOCK_TASKS=1 (PERSONA_MOCK_HUB)")
        }
        hub = h
        _ = try? Data(contentsOf: URL(string: hub + "/mock/down?s=0")!)
        _ = try? Data(contentsOf: URL(string: hub + "/mock/delay?ms=0")!)
        _ = try? Data(contentsOf: URL(string: hub + "/mock/reset")!)
        _ = try? Data(contentsOf: URL(string: hub + "/mock/paging?on=1")!)
    }

    override func tearDownWithError() throws {
        _ = try? Data(contentsOf: URL(string: hub + "/mock/down?s=0")!)
        _ = try? Data(contentsOf: URL(string: hub + "/mock/delay?ms=0")!)
        _ = try? Data(contentsOf: URL(string: hub + "/mock/paging?on=0")!)
        _ = try? Data(contentsOf: URL(string: hub + "/mock/reset")!)
    }

    /// Synthetic ~3,600-byte, ~20-newline Markdown reply with headings and dense bullet items containing inline code
    /// that wrap into ~85-100 visual lines (~2.5-3 iPhone screens tall).
    private var denseBulletedReply: String {
        let lines = [
            "### 一、\(headMarker)：样本配置与结构说明",
            "- **读取与缓存边界**：先确认 `sample_manifest.json` 中的字段映射顺序，把重复出现的配置片段合并到只读结构体里，再按 `page_window` 的固定步长做分页预热，避免首屏加载时在主线程反复解析相同内容导致掉帧。",
            "- **列表项折行密度**：每个条目都包含完整的中文说明和若干行内代码标识符，例如 `row_metric_cache`、`layout_anchor_id` 与 `scroll_offset_guard`，这样在手机宽度下会自动折成四到五行，整体高度跨越多屏。",
            "- **状态同步顺序**：本地界面在收到响应后先写入快照索引，再更新视图层的 `visible_span` 标记；如果历史记录页正在后台补齐，必须保持当前阅读位置稳定，不能在拖动过程中突然跳回最底部或出现整块空白。",
            "- **边界回退策略**：当单条回复包含多个小节与连续项目符号时，切分逻辑需要保留原有的标题层级和列表缩进，同时保证代码块 `render_pass_check` 与引用链接在每一段里都能独立解析且样式完全一致。",
            "- **长按与选择兼容**：无论回复被拆成多少个连续气泡段落，长按任意位置都应抬起整条完整回复并支持全文复制、文本选择与翻译切换，底部时间戳和快捷操作栏仍然只显示在最后一段下方。",
            "### 二、\(midMarker)：滚动过程与可见性检查",
            "- **向上拖动观察点**：从最新回复底部缓慢向下拉动手指查看上方较早内容时，当前可见区域内的列表条目应当持续停留在屏幕上，不能因为虚拟列表重估高度而在松手前或松手后突然整段消失。",
            "- **视口几何对齐**：翻转列表的顶部边距和底部输入区高度变化会直接影响 `content_inset_top` 与 `viewport_bounds`，因此需要在布局稳定后核对首行偏移量，防止旧的估算值把整条回复推到屏幕外。",
            "- **多屏高度估算**：对于只有二十来个换行符但中文字符密度很高的回复，仅靠字节数或原始换行数判断会严重低估真实高度，必须结合折行后的视觉行数 `wrapped_line_estimate` 来决定拆分粒度。",
            "- **极简回复工作行**：开启极简回复模式后，折叠的完成步骤行会紧贴在长回复下方，占据最底部的索引位置；此时上方长回复如果发生回收缺失，自愈检测同样需要覆盖工作行之上的空白区域。",
            "- **历史分页预加载**：如果首屏可见行数较少，刚在最新长回复内部开始向上滑动时不应立即触发历史分页请求 `load_older_page`，以免新加载的旧记录在手指拖动中途触发列表重排。",
            "### 三、回归清单与验收记录",
            "- **浅色与深色外观**：连续气泡段落之间不应出现透明缝隙、双倍内边距或多余圆角，第一段保留顶部圆角，中间段采用直角衔接，最后一段保留底部圆角，整体观感与整块灰底气泡保持一致。",
            "- **停手后恢复稳定**：即使在极端滑动速度下触发一次布局修复，恢复逻辑也应停留在用户松手时的阅读位置附近，不能把画面拉回最底部，也不应在静止状态下反复重建列表。",
            "- **交互回归验证**：完成滚动检查后继续核对附件卡片 `attachment_row`、端口标签、引用回复与问题已读跨度 `question_read_span`，确认拆分后的多段标识映射不会影响任何现有功能。",
            "- **最终状态确认**：以上所有段落均为自动测试构造的通用示例文本，仅用于验证长文本折行与滚动渲染稳定性，不涉及任何真实业务数据，最后附带\(tailMarker)便于定位末尾。"
        ]
        return lines.joined(separator: "\n")
    }

    @MainActor func testDenseBulletedAssistantReplyStaysVisibleDuringUpwardDrag() throws {
        try runUpwardDragCheck(chat: mainAssistant, scheme: "light", minimalReplies: false, reopenBeforeDrag: false, simulateMissingNewest: false, tag: "standard-light")
        try runUpwardDragCheck(chat: mainAssistant, scheme: "dark", minimalReplies: false, reopenBeforeDrag: true, simulateMissingNewest: false, tag: "standard-dark-reopen")
    }

    @MainActor func testDenseBulletedAssistantReplyStaysVisibleWithMinimalReplies() throws {
        try runUpwardDragCheck(chat: idleAssistant, scheme: "light", minimalReplies: true, reopenBeforeDrag: false, simulateMissingNewest: false, tag: "minimal-light")
    }

    @MainActor func testMissingNewestRowWithoutPendingBubbleMendsAndPreservesScrollSpot() throws {
        try runUpwardDragCheck(chat: mainAssistant, scheme: "light", minimalReplies: false, reopenBeforeDrag: false, simulateMissingNewest: true, tag: "mend-newest")
    }

    @MainActor private func runUpwardDragCheck(
        chat: String,
        scheme: String,
        minimalReplies: Bool,
        reopenBeforeDrag: Bool,
        simulateMissingNewest: Bool,
        tag: String
    ) throws {
        _ = try? Data(contentsOf: URL(string: hub + "/mock/reset")!)
        _ = try? Data(contentsOf: URL(string: hub + "/mock/paging?on=1")!)

        var extra: [String] = []
        if minimalReplies { extra += ["-assistant.minimalReplies", "YES"] }
        if simulateMissingNewest { extra += ["-showMissingNewestRow", "YES"] }
        var app = launch(chat: chat, fresh: true, scheme: scheme, extra: extra)
        let ready = waitRows(app, 25) { ($0["lines"] as? Int ?? 0) > 0 && $0["newest"] as? Bool == true && $0["dragging"] as? Bool == false }
        let linesBeforeReply = ready["lines"] as? Int ?? 0
        XCTAssertGreaterThan(linesBeforeReply, 0, "\(tag): transcript did not load: \(ready)")

        let reply = denseBulletedReply
        if minimalReplies {
            _ = try mock("narrate", ["step": "start", "words": "Checking the sample notes.", "steps": "1", "ms": "80"])
            _ = try mock("narrate", ["step": "finish", "answer": reply])
        } else {
            _ = try mock("say", ["user": "请整理这份多节示例清单", "text": reply])
        }

        let tail = app.staticTexts.matching(NSPredicate(format: "label CONTAINS %@", tailMarker)).firstMatch
        XCTAssertTrue(tail.waitForExistence(timeout: 20), "\(tag): long reply tail did not appear")
        _ = waitRows(app, 8) { resting($0) && ($0["listGap"] as? Int ?? 999) <= 2 }

        if reopenBeforeDrag {
            app.terminate()
            app = launch(chat: chat, fresh: true, scheme: scheme, extra: extra)
            XCTAssertTrue(app.staticTexts.matching(NSPredicate(format: "label CONTAINS %@", tailMarker)).firstMatch.waitForExistence(timeout: 20),
                          "\(tag): long reply tail did not appear after reopen")
        }

        let before = waitRows(app, 8) { resting($0) && ($0["listGap"] as? Int ?? 999) <= 2 }
        shot(app, "\(tag)-0-before")
        print("VERIFY[\(tag)] bytes=\(reply.utf8.count) newlines=\(reply.filter { $0 == "\n" }.count) before=\(before)")

        // Confirm the ~3,700-byte reply split into multiple rows (at least 3 parts -> +4 lines with user prompt).
        if !reopenBeforeDrag {
            let linesAfterReply = before["lines"] as? Int ?? 0
            XCTAssertGreaterThanOrEqual(linesAfterReply - linesBeforeReply, 4,
                                        "\(tag): expected multi-part split of dense CJK reply (\(linesBeforeReply) -> \(linesAfterReply)): \(before)")
        }
        let itemsBeforeDrag = before["items"] as? Int ?? 0

        let list = try XCTUnwrap(app.scrollViews.allElementsBoundByIndex.max { $0.frame.height < $1.frame.height })

        // Step 1: drag downward (scrolling upward toward older history inside the multi-screen reply).
        // For `mend-newest`, keep the drag within the newest slice's height (~120 pt) so the newest part still
        // intersects the viewport when `-showMissingNewestRow YES` drops it from `drawnLines`.
        let start1 = list.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.35))
        let drag1Distance: CGFloat = simulateMissingNewest ? 120 : 240
        start1.press(forDuration: 0.03, thenDragTo: start1.withOffset(CGVector(dx: 0, dy: drag1Distance)), withVelocity: .slow, thenHoldForDuration: 0.25)
        let mid1 = rows(app)
        shot(app, "\(tag)-1-drag1-immediate")
        let settled1: [String: Any]
        if simulateMissingNewest {
            settled1 = waitRows(app, 10) {
                resting($0) && ($0["missingRowMends"] as? Int ?? 0) >= 1 && ($0["listGap"] as? Int ?? 0) > 50
            }
            XCTAssertEqual(settled1["missingRowMends"] as? Int, 1, "\(tag): expected single row-0 mend: \(settled1)")
            XCTAssertGreaterThan(settled1["listGap"] as? Int ?? 0, 50, "\(tag): row-0 mend should preserve scrolled spot: \(settled1)")
        } else {
            settled1 = waitRows(app, 5, resting)
            XCTAssertEqual(settled1["missingRowMends"] as? Int, 0, "\(tag): unexpected mend during healthy scroll: \(settled1)")
            // First drag inside the newest multi-screen reply must not trigger premature older-page prefetch.
            XCTAssertEqual(settled1["items"] as? Int, itemsBeforeDrag,
                           "\(tag): prefetchOlder fired prematurely while still scrolling inside newest reply: \(itemsBeforeDrag) -> \(settled1)")
        }
        shot(app, "\(tag)-2-drag1-settled")
        print("VERIFY[\(tag)] drag1 immediate=\(mid1)")
        print("VERIFY[\(tag)] drag1 settled=\(settled1)")

        // Verify long-press lift (`AnswerPartsLift`) on a split boxed Assistant reply shows Copy & Select Text and dismisses cleanly.
        if tag == "standard-light" {
            let pressPoint = list.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.45))
            pressPoint.press(forDuration: 0.8)
            let copyButton = app.buttons["复制"].firstMatch
            let selectTextButton = app.buttons["选择文本"].firstMatch
            XCTAssertTrue(copyButton.waitForExistence(timeout: 5), "\(tag): long-press lift did not show Copy")
            XCTAssertTrue(selectTextButton.exists, "\(tag): long-press lift did not show Select Text")
            shot(app, "\(tag)-lift-menu")
            // Tapping Copy exercises full-reply copy from a split boxed part and dismisses the lifted overlay.
            copyButton.tap()
            XCTAssertTrue(copyButton.waitForNonExistence(timeout: 5), "\(tag): lifted menu did not dismiss after Copy")
        }

        // Step 2: continue scrolling upward further through the reply.
        let start2 = list.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.30))
        start2.press(forDuration: 0.03, thenDragTo: start2.withOffset(CGVector(dx: 0, dy: 300)), withVelocity: .default, thenHoldForDuration: 0.25)
        let mid2 = rows(app)
        shot(app, "\(tag)-3-drag2-immediate")
        let settled2 = waitRows(app, 5, resting)
        shot(app, "\(tag)-4-drag2-settled")
        print("VERIFY[\(tag)] drag2 immediate=\(mid2)")
        print("VERIFY[\(tag)] drag2 settled=\(settled2)")

        // Step 3: scroll further upward toward the head of the reply and older history.
        let start3 = list.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.25))
        start3.press(forDuration: 0.02, thenDragTo: start3.withOffset(CGVector(dx: 0, dy: 420)), withVelocity: .fast, thenHoldForDuration: 0.05)
        let settled3 = waitRows(app, 5, resting)
        shot(app, "\(tag)-5-drag3-settled")
        print("VERIFY[\(tag)] drag3 settled=\(settled3)")

        let drawn1 = settled1["drawn"] as? Int ?? 0
        let drawn2 = settled2["drawn"] as? Int ?? 0
        let drawn3 = settled3["drawn"] as? Int ?? 0
        XCTAssertGreaterThan(drawn1, 0, "\(tag): viewport went blank after drag1: \(settled1)")
        XCTAssertGreaterThan(drawn2, 0, "\(tag): viewport went blank after drag2: \(settled2)")
        XCTAssertGreaterThan(drawn3, 0, "\(tag): viewport went blank after drag3: \(settled3)")

        let anyReplyText = app.staticTexts.matching(
            NSPredicate(format: "label CONTAINS %@ OR label CONTAINS %@ OR label CONTAINS %@", headMarker, midMarker, tailMarker)
        ).firstMatch
        XCTAssertTrue(anyReplyText.exists, "\(tag): reply content disappeared from screen after upward scroll")

        app.terminate()
    }

    private func mock(_ path: String, _ parameters: [String: String]) throws -> Data {
        var c = URLComponents(string: hub + "/mock/" + path)!
        c.queryItems = parameters.map { URLQueryItem(name: $0.key, value: $0.value) }
        return try Data(contentsOf: c.url!)
    }

    private func resting(_ r: [String: Any]) -> Bool { r["dragging"] as? Bool == false }

    @MainActor private func waitRows(_ app: XCUIApplication, _ timeout: TimeInterval, _ ok: ([String: Any]) -> Bool) -> [String: Any] {
        let deadline = Date().addingTimeInterval(timeout)
        var r = rows(app)
        while !ok(r), Date() < deadline {
            RunLoop.current.run(until: Date().addingTimeInterval(0.25))
            r = rows(app)
        }
        return r
    }

    @MainActor private func launch(chat: String, fresh: Bool, scheme: String = "light", extra: [String] = []) -> XCUIApplication {
        let app = XCUIApplication()
        let pair = "persona://pair?url=" + hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        app.launchArguments = ["-pairURL", pair, "-tab", "assistant", "-dev.openChat", "", "-openAssistant", chat,
                               "-probes", "YES", "-showSameIcon", "YES", "-ui.scheme", scheme] + (fresh ? ["-openChatsFresh", "YES"] : []) + extra
        app.launchPinned()
        return app
    }

    @MainActor private func rows(_ app: XCUIApplication) -> [String: Any] {
        app.probeEnvelope("chat-rows", page: "assistant")?["v"] as? [String: Any] ?? [:]
    }

    @MainActor private func shot(_ app: XCUIApplication, _ name: String) {
        let file = "long-reply-" + name
        let attachment = XCTAttachment(screenshot: app.screenshot())
        attachment.name = file
        attachment.lifetime = .keepAlways
        add(attachment)
        if let dir = ProcessInfo.processInfo.environment["PERSONA_SHOTS"] {
            try? FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: true)
            try? app.screenshot().pngRepresentation.write(to: URL(fileURLWithPath: "\(dir)/\(file).png"))
        }
    }
}
