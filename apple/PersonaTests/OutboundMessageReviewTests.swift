import Foundation
import SwiftUI
import Testing
import UIKit
@testable import Persona
import PersonaWire

/// Body-completeness rule for outward approval cards.
/// Every case is decoded from the real wire shape so the test fails if the hub fields stop being consumed.
@MainActor
struct OutboundMessageReviewTests {
    private func interaction(_ extra: String = "") throws -> Interaction {
        let json = #"{"id":"ix_outbound","machine_id":"m","session_id":"","kind":"permission","tool_name":"message_send","summary":"Send note to Ops","outward_write":true"# + extra + "}"
        return try JSON.decoder.decode(Interaction.self, from: Data(json.utf8))
    }

    private func preview(_ fields: String) -> String {
        // Callers historically include the object's closing brace; tolerate it so the wrapper adds exactly one.
        let inner = fields.hasSuffix("}") ? String(fields.dropLast()) : fields
        return #","message_preview":{"# + inner + "}"
    }

    @Test func decodesPreviewAndOutwardFlagAndReencodesThem() throws {
        let ix = try interaction(preview(#""channel":"mail_send","subject":"Hello","body":"Line one\n\nLine three","attachments":["a.pdf"],"truncated":true,"truncation_reason":"preview_cap","original_runes":8001}"#))
        #expect(ix.outwardWrite == true)
        #expect(ix.messagePreview?.channel == "mail_send")
        #expect(ix.messagePreview?.subject == "Hello")
        #expect(ix.messagePreview?.attachments == ["a.pdf"])
        #expect(ix.messagePreview?.truncated == true)
        #expect(ix.messagePreview?.originalRunes == 8001)

        let encoded = try JSON.encoder.encode(ix)
        let reparsed = try JSON.decoder.decode(Interaction.self, from: encoded)
        #expect(reparsed.messagePreview == ix.messagePreview)
        #expect(reparsed.outwardWrite == true)
    }

    @Test func decodesRecipientMentionsAndReplyMetadata() throws {
        let ix = try interaction(preview(#""target_name":"Ops room","target_id":"oc_1","mentions":["@all","Alex","@Sam"],"reply_preview":"Alex: see below"}"#))
        #expect(ix.messagePreview?.targetDisplay == "Ops room")
        #expect(ix.messagePreview?.visibleMentions == ["all", "Alex", "Sam"])
        #expect(ix.messagePreview?.replyDisplay == "Alex: see below")

        let idOnly = try interaction(preview(#""target_id":"oc_2","mentions":["@"]}"#))
        #expect(idOnly.messagePreview?.targetDisplay == "oc_2")
        #expect(idOnly.messagePreview?.visibleMentions.isEmpty == true)
    }

    @Test func blockedReviewMakesCardRequireInputWithoutRequiresReviewFlag() throws {
        let truncated = try interaction(preview(#""body":"prefix","truncated":true}"#))
        #expect(truncated.requiresFullCardReview == false)
        #expect(truncated.outboundMessageReview?.isBlocked == true)
        #expect(truncated.requiresInput == true)

        let complete = try interaction(preview(#""body":"Full message.""#))
        #expect(complete.requiresInput == false)
    }

    @Test func fullMultiParagraphBodyIsTheDisplayedBodyAndCanAllow() throws {
        let body = "First paragraph.\n\nSecond paragraph.\n\nLast paragraph marker ZEBRA."
        let ix = try interaction(preview(#""body":"\#(body.replacingOccurrences(of: "\n", with: "\\n"))""#))
        let review = try #require(ix.outboundMessageReview)
        #expect(review.blockReason == nil)
        #expect(review.isBlocked == false)
        #expect(review.body == body)
        #expect(review.body?.contains("Last paragraph marker ZEBRA.") == true)
        #expect(ix.outboundApprovalAllowed(Resolution(allow: true)))
    }

    @Test func truncatedPreviewWithoutEditableDraftBlocksEvenWithAttachments() throws {
        let ix = try interaction(preview(#""body":"prefix","truncated":true,"truncation_reason":"preview_cap","attachments":["a.pdf"]}"#))
        let review = try #require(ix.outboundMessageReview)
        #expect(review.truncated == true)
        #expect(review.isBlocked == true)
        #expect(review.attachments == ["a.pdf"])
        #expect(ix.outboundApprovalAllowed(Resolution(allow: true)) == false)
        // Deny and clarification are never blocked.
        #expect(ix.outboundApprovalAllowed(Resolution(allow: false)) == true)
    }

    @Test func truncatedPreviewWithoutOriginalLengthStillBlocks() throws {
        let ix = try interaction(preview(#""body":"prefix","truncated":true}"#))
        let review = try #require(ix.outboundMessageReview)
        #expect(review.isBlocked == true)
        #expect(review.blockReason?.isEmpty == false)
    }

    @Test func completeAttachmentOnlyPreviewCanAllowAndKeepsEveryAttachmentName() throws {
        let ix = try interaction(preview(#""attachments":["quarterly-report.pdf","budget.xlsx"]}"#))
        let review = try #require(ix.outboundMessageReview)
        #expect(review.isBlocked == false)
        #expect(review.textless == true)
        #expect(review.body == nil)
        #expect(review.subject == nil)
        #expect(review.attachments == ["quarterly-report.pdf", "budget.xlsx"])
        #expect(ix.outboundApprovalAllowed(Resolution(allow: true)))
    }

    @Test func completeSubjectOnlyPreviewCanAllowAndShowsSubject() throws {
        let ix = try interaction(preview(#""subject":"Weekly digest","body":""}"#))
        let review = try #require(ix.outboundMessageReview)
        #expect(review.isBlocked == false)
        #expect(review.textless == true)
        #expect(review.subject == "Weekly digest")
        #expect(review.attachments.isEmpty)
    }

    @Test func whitespaceOnlySubjectCountsAsMissing() throws {
        let ix = try interaction(preview("\"subject\":\"   \",\"body\":\"\""))
        let review = try #require(ix.outboundMessageReview)
        #expect(review.subject == nil)
        #expect(review.isBlocked == true)
    }

    @Test func duplicateAttachmentNamesArePreserved() throws {
        let ix = try interaction(preview(#""attachments":["report.pdf","report.pdf"]}"#))
        let review = try #require(ix.outboundMessageReview)
        #expect(review.attachments == ["report.pdf", "report.pdf"])
        #expect(review.isBlocked == false)
    }

    @Test func completeEmptyPreviewWithoutSubjectAttachmentsOrDraftBlocksAsMissing() throws {
        let ix = try interaction(preview(#""body":""}"#))
        let review = try #require(ix.outboundMessageReview)
        #expect(review.isBlocked == true)
        #expect(review.blockReason?.isEmpty == false)
        #expect(ix.outboundApprovalAllowed(Resolution(allow: true, always: true)) == false)
    }

    @Test func previewLessOutwardCardKeepsExistingBehavior() throws {
        // Files/images, unparseable commands and file-only tools carry no preview; no new gate or hint is added.
        let ix = try interaction(#","tool_name":"larkcli","summary":"lark-cli im message create --file report.pdf""#)
        #expect(ix.outboundMessageReview == nil)
        #expect(ix.outboundApprovalAllowed(Resolution(allow: true)))
    }

    @Test func decisionClassAloneDoesNotTriggerTheBodyGate() throws {
        let ix = try interaction(#","decision_class":"outward","summary":"ordinary extension write""#)
        #expect(ix.outboundMessageReview == nil)
    }

    @Test func completeEditableDraftAllowsEvenWhenPreviewIsTruncated() throws {
        let ix = try interaction(preview(#""body":"cut prefix","truncated":true}"#) + #","editable_text":"Complete edited draft""#)
        let review = try #require(ix.outboundMessageReview)
        #expect(review.isBlocked == false)
        let draft = PermissionApprovalDraft(interaction: ix)
        #expect(draft.canAllow == true)
        #expect(draft.allowResolution(for: ix) != nil)
    }

    @Test func draftCanAllowMirrorsMissingBodyBlock() throws {
        let ix = try interaction(preview(#""body":""}"#))
        let draft = PermissionApprovalDraft(interaction: ix)
        #expect(draft.canAllow == false)
        #expect(draft.allowResolution(for: ix) == nil)
        #expect(draft.denyResolution().allow == false)
    }

    @Test func requiresReviewDoesNotBlockWhenBodyIsComplete() throws {
        let ix = try interaction(preview(#""body":"Full message.""#) + #","requires_review":true"#)
        let review = try #require(ix.outboundMessageReview)
        #expect(review.isBlocked == false)
        #expect(ix.requiresFullCardReview == true)
        #expect(ix.outboundApprovalAllowed(Resolution(allow: true)))
    }
}

/// Rendering in both form variants and both visual styles, plus direct-button submission on the plain style, where
/// the Allow/Deny buttons call the same shared guard.
@MainActor
@Suite(.serialized)
struct OutboundMessageCardUITests {
    private let resolvePath = "/api/v1/interactions/ix_outbound/resolve"

    private func json(_ extra: String) -> String {
        #"{"id":"ix_outbound","machine_id":"m","session_id":"","kind":"permission","tool_name":"message_send","summary":"Send note to Ops","outward_write":true"# + extra + "}"
    }

    private func host(_ ix: Interaction, agent: Bool = false) throws -> (UIWindow, AppModel, FakeHub) {
        var ix = ix
        if agent { ix.agent = "claude" }
        let hub = FakeHub()
        hub.on("POST", resolvePath, json: #"{"ok":true}"#)
        let model = AppModel(stateFolder: FileManager.default.temporaryDirectory.appending(path: "outbound-card-\(UUID().uuidString)"))
        model.forgetRestoredForTests()
        model.apiForTests = hub.client
        model.replaceInteractions("", [ix])
        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        window.frame = CGRect(x: 0, y: 0, width: 390, height: 844)
        let root: AnyView = agent ? AnyView(AgentPermissionForm(interaction: ix)) : AnyView(PermissionForm(interaction: ix))
        window.rootViewController = UIHostingController(rootView: root.environment(model))
        window.isHidden = false
        window.layoutIfNeeded()
        return (window, model, hub)
    }

    private func elements(in window: UIWindow) -> [RuntimeCLI.Element] {
        RuntimeCLI.elements(matching: [:]).filter { RuntimeCLI.view(of: $0.object)?.window === window }
    }

    private func waitFor(in window: UIWindow, timeout: Int = 40, _ predicate: ([RuntimeCLI.Element]) -> Bool) async {
        for _ in 0..<timeout where !predicate(elements(in: window)) {
            try? await Task.sleep(for: .milliseconds(100))
        }
    }

    private func button(in window: UIWindow, containing text: String) -> RuntimeCLI.Element? {
        elements(in: window).first { $0.traits.contains(.button) && $0.label.contains(text) }
    }

    /// The actual Allow/Approve action button (not the question title), matched exactly or by its option-label
    /// prefix when the BeautifulUI choice also exposes its detail in the accessibility label.
    private func allowButton(in window: UIWindow, agent: Bool) -> RuntimeCLI.Element? {
        // The plain Agent form hardcodes "Approve"; the BeautifulUI choices follow agentName, which can be nil
        // without a loaded session, so accept either exact option label (with an optional detail suffix).
        let options = [
            String(localized: "Approve [Interaction Views 905819]"),
            String(localized: "Allow [Notification Actions ce7ef2]"),
        ]
        return elements(in: window).first { element in
            guard element.traits.contains(.button) else { return false }
            return options.contains { option in
                element.label == option
                    || element.label.hasPrefix(option + " ")
                    || element.label.hasPrefix(option + "\n")
                    || element.label.hasPrefix(option + "·")
            }
        }
    }

    private func automation(_ on: Bool) throws {
        let handle = try #require(dlopen("/usr/lib/libAccessibility.dylib", RTLD_NOW))
        let set = try #require(dlsym(handle, "_AXSSetAutomationEnabled"))
        typealias Enable = @convention(c) (Int32) -> Void
        unsafeBitCast(set, to: Enable.self)(on ? 1 : 0)
    }

    private func capture(_ window: UIWindow, _ name: String) {
        guard let dir = ProcessInfo.processInfo.environment["PERSONA_SHOTS"], !dir.isEmpty else { return }
        let image = UIGraphicsImageRenderer(bounds: window.bounds).image { _ in
            window.drawHierarchy(in: window.bounds, afterScreenUpdates: true)
        }
        guard let data = image.pngData() else { return }
        try? FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: true)
        try? data.write(to: URL(fileURLWithPath: dir + "/\(name).png"))
    }

    private func decode(_ extra: String) throws -> Interaction {
        try JSON.decoder.decode(Interaction.self, from: Data(json(extra).utf8))
    }

    @Test(arguments: [(AppStyle.glass, false), (.beautiful, false), (.glass, true), (.beautiful, true)])
    func fullBodyVisibleAndAllowEnabledInBothStylesAndForms(style: AppStyle, agent: Bool) async throws {
        try automation(true); defer { try? automation(false) }
        let previous = AppStyle.current
        AppStyle.current = style
        defer { AppStyle.current = previous }
        let body = "First paragraph.\n\nSecond paragraph.\n\nLast paragraph marker ZEBRA."
        let escaped = body.replacingOccurrences(of: "\n", with: "\\n")
        let ix = try decode(#","message_preview":{"body":"\#(escaped)"}"#)
        let (window, _, hub) = try host(ix, agent: agent)
        defer { window.isHidden = true }

        await waitFor(in: window) { $0.contains { $0.id == "outbound-message-body" } }
        try? await Task.sleep(for: .milliseconds(900))
        let labels = elements(in: window).map(\.label).joined(separator: "\n")
        #expect(labels.contains("Last paragraph marker ZEBRA."))
        let allow = try #require(allowButton(in: window, agent: agent), "the Allow action button is missing")
        #expect(!allow.traits.contains(.notEnabled))
        capture(window, "ios-full-\(style)-\(agent)")
        #expect(hub.sent("POST", resolvePath).isEmpty)
    }

    @Test(arguments: [(AppStyle.glass, false), (.beautiful, false), (.glass, true), (.beautiful, true)])
    func truncatedBodyDisablesAllowInBothStylesAndForms(style: AppStyle, agent: Bool) async throws {
        try automation(true); defer { try? automation(false) }
        let previous = AppStyle.current
        AppStyle.current = style
        defer { AppStyle.current = previous }
        let ix = try decode(#","message_preview":{"body":"prefix","truncated":true}"#)
        let (window, _, hub) = try host(ix, agent: agent)
        defer { window.isHidden = true }

        await waitFor(in: window) { $0.contains { $0.id == "outbound-message-blocked" } }
        try? await Task.sleep(for: .milliseconds(900))
        let allow = try #require(allowButton(in: window, agent: agent), "the Allow action button is missing")
        #expect(allow.traits.contains(.button))
        #expect(allow.traits.contains(.notEnabled), "Allow must be disabled for a truncated body")
        allow.object.accessibilityActivate()
        try? await Task.sleep(for: .milliseconds(400))
        #expect(hub.sent("POST", resolvePath).isEmpty, "activating a disabled Allow sent a resolution")
        let deny = button(in: window, containing: String(localized: "Deny"))
        #expect(deny != nil)
        capture(window, "ios-truncated-\(style)-\(agent)")
    }

    @Test(arguments: [AppStyle.glass, .beautiful])
    func subjectAndAttachmentsVisibleInBothStyles(style: AppStyle) async throws {
        try automation(true); defer { try? automation(false) }
        let previous = AppStyle.current
        AppStyle.current = style
        defer { AppStyle.current = previous }
        let ix = try decode(#","message_preview":{"subject":"Weekly digest","attachments":["quarterly-report.pdf","budget.xlsx","quarterly-report.pdf"]}"#)
        let (window, _, _) = try host(ix)
        defer { window.isHidden = true }

        await waitFor(in: window) { $0.contains { $0.id == "outbound-message-attachments" } }
        try? await Task.sleep(for: .milliseconds(900))
        let labels = elements(in: window).map(\.label).joined(separator: "\n")
        #expect(labels.contains("quarterly-report.pdf"))
        #expect(labels.contains("budget.xlsx"))
        #expect(labels.components(separatedBy: "quarterly-report.pdf").count - 1 == 2, "duplicate attachment names must both render")
        #expect(labels.contains("Weekly digest"))
        capture(window, "ios-textless-\(style)")
    }

    // Direct buttons are the plain-style (glass) form's approval entries; exercise the shared guard end to end.
    @Test(arguments: [false, true])
    func plainFormAllowAndDenySendTheRightResolution(agent: Bool) async throws {
        try automation(true); defer { try? automation(false) }
        let previous = AppStyle.current
        AppStyle.current = .glass
        defer { AppStyle.current = previous }

        let full = try decode(#","message_preview":{"body":"Complete body."}"#)
        let (window, _, hub) = try host(full, agent: agent)
        defer { window.isHidden = true }
        await waitFor(in: window) { $0.contains { $0.id == "outbound-message-body" } }
        let allowLabel = String(localized: agent ? "Approve [Interaction Views 905819]" : "Allow [Notification Actions ce7ef2]")
        let allow = try #require(button(in: window, containing: allowLabel))
        allow.object.accessibilityActivate()
        var requests = hub.sent("POST", resolvePath)
        for _ in 0..<30 where requests.isEmpty {
            try? await Task.sleep(for: .milliseconds(100))
            requests = hub.sent("POST", resolvePath)
        }
        let request = try #require(requests.first)
        let answer = try JSON.decoder.decode(Resolution.self, from: try #require(request.body))
        #expect(answer.allow == true)
    }

    @Test(arguments: [false, true])
    func plainFormDenyStillSendsForATruncatedBody(agent: Bool) async throws {
        try automation(true); defer { try? automation(false) }
        let previous = AppStyle.current
        AppStyle.current = .glass
        defer { AppStyle.current = previous }

        let truncated = try decode(#","message_preview":{"body":"prefix","truncated":true}"#)
        let (window, _, hub) = try host(truncated, agent: agent)
        defer { window.isHidden = true }
        await waitFor(in: window) { $0.contains { $0.id == "outbound-message-blocked" } }
        let deny = try #require(button(in: window, containing: String(localized: "Deny")))
        deny.object.accessibilityActivate()
        var requests = hub.sent("POST", resolvePath)
        for _ in 0..<30 where requests.isEmpty {
            try? await Task.sleep(for: .milliseconds(100))
            requests = hub.sent("POST", resolvePath)
        }
        let request = try #require(requests.first)
        let answer = try JSON.decoder.decode(Resolution.self, from: try #require(request.body))
        #expect(answer.allow == false)
        #expect(hub.sent("POST", resolvePath).count == 1)
    }

    @Test(arguments: [false, true])
    func metadataRowsShowOnceWithAndWithoutEditableDraft(editable: Bool) async throws {
        try automation(true); defer { try? automation(false) }
        let previous = AppStyle.current
        AppStyle.current = .glass
        defer { AppStyle.current = previous }

        var extra = #","message_preview":{"target_name":"Ops room","target_id":"oc_1","mentions":["Alex"],"reply_preview":"Alex: quoted text","body":"Preview body."}"#
        if editable { extra += #","editable_text":"Draft body once""# }
        let ix = try decode(extra)
        let (window, _, _) = try host(ix)
        defer { window.isHidden = true }

        await waitFor(in: window) { $0.contains { $0.id == "outbound-message-target" } }
        let elements = elements(in: window)
        let labels = elements.map(\.label).joined(separator: "\n")
        #expect(labels.contains("Ops room"))
        #expect(labels.contains("@Alex"))
        #expect(labels.contains("Alex: quoted text"))
        #expect(elements.filter { $0.id == "outbound-message-target" }.count == 1)
        if editable {
            #expect(elements.filter { $0.id == "outbound-message-body" }.isEmpty)
            #expect(labels.components(separatedBy: "Draft body once").count - 1 == 1)
        } else {
            #expect(elements.filter { $0.id == "outbound-message-body" }.count == 1)
            #expect(labels.components(separatedBy: "Preview body.").count - 1 == 1)
        }
        capture(window, editable ? "ios-metadata-editable" : "ios-metadata-plain")
    }

}
