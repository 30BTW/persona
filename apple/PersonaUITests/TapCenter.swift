import XCTest

extension XCUIElement {
    /// Taps the middle of the element, where a finger (and VoiceOver) does. For the round glass buttons of the Persona
    /// tab's top bar (Chat History, New Chat): on iOS 27.0 `tap()` lands about 4 pt inside the frame's top-left corner, outside
    /// the circle the button takes touches in, and nothing happens (an iPhone 17 Pro simulator, 2026-10-31).
    func tapCenter() {
        coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.5)).tap()
    }
}

extension XCUIApplication {
    /// Tap the transcript gutter, not a message or work summary. Stay in the composer's column on iPad.
    func tapChatMargin(above field: XCUIElement) {
        let box = field.frame
        let add = buttons["shell-composer-add"].firstMatch
        let leading = add.exists ? add.frame.minX : box.minX
        let point = CGPoint(x: max(frame.minX + 6, leading - 6), y: frame.minY + (box.minY - frame.minY) * 0.65)
        let keyboard = keyboards.firstMatch
        let x = keyboard.exists && keyboard.frame.contains(point) ? box.maxX : point.x
        coordinate(withNormalizedOffset: .zero).withOffset(CGVector(dx: x - frame.minX, dy: point.y - frame.minY)).tap()
    }
}
