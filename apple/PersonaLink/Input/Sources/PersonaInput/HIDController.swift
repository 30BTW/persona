import Foundation
import CoreGraphics
import PersonaInputKit
#if os(macOS)

/// Posts generic HID actions through the Persona Input helper's own Accessibility identity.
/// Every modifier/button down is tracked by the session arbiter and released on preempt/stop/crash.
final class HIDController {
    private let source: CGEventSource?
    /// Serializes lastPoint access and event posting across the socket thread and the tap thread.
    private let lock = NSLock()
    /// Last pointer location for mouse-up/release events that carry no coordinates.
    private var lastPoint: CGPoint = .zero

    init() {
        source = CGEventSource(stateID: .hidSystemState)
        if let source {
            source.userData = SyntheticEvent.marker
        }
    }

    private func setLastPoint(_ point: CGPoint) {
        lock.lock(); lastPoint = point; lock.unlock()
    }

    private func currentPoint() -> CGPoint {
        lock.lock(); defer { lock.unlock() }
        return lastPoint
    }

    // MARK: mouse

    func click(x: Int, y: Int, button: String, double: Bool, right: Bool) {
        let point = CGPoint(x: x, y: y)
        setLastPoint(point)
        let mouseButton: CGMouseButton = right ? .right : (button == "middle" ? .center : .left)
        let down = downType(for: mouseButton)
        let up = upType(for: mouseButton)
        post(mouseEvent(down, point: point, button: mouseButton, clickState: 1))
        if double {
            // A double click is down/up/down/up; the second pair carries clickState 2.
            post(mouseEvent(up, point: point, button: mouseButton, clickState: 1))
            post(mouseEvent(down, point: point, button: mouseButton, clickState: 2))
            post(mouseEvent(up, point: point, button: mouseButton, clickState: 2))
        } else {
            post(mouseEvent(up, point: point, button: mouseButton, clickState: 1))
        }
    }

    func mouseDown(x: Int, y: Int, button: String) {
        let point = CGPoint(x: x, y: y)
        setLastPoint(point)
        let b: CGMouseButton = button == "right" ? .right : (button == "middle" || button == "center" ? .center : .left)
        post(mouseEvent(downType(for: b), point: point, button: b, clickState: 1))
    }

    func mouseUp(x: Int, y: Int, button: String) {
        let point = CGPoint(x: x, y: y)
        setLastPoint(point)
        let b: CGMouseButton = button == "right" ? .right : (button == "middle" || button == "center" ? .center : .left)
        post(mouseEvent(upType(for: b), point: point, button: b, clickState: 1))
    }

    /// Releases a button at the last known pointer location. Pure release calls carry neither coordinates nor a
    /// ref; this must not overwrite `lastPoint` with (0,0).
    func mouseUpAtLastPoint(button: String) {
        let b: CGMouseButton = button == "right" ? .right : (button == "middle" || button == "center" ? .center : .left)
        post(mouseEvent(upType(for: b), point: currentPoint(), button: b, clickState: 1))
    }

    private func downType(for button: CGMouseButton) -> CGEventType {
        switch button {
        case .right: return .rightMouseDown
        case .center: return .otherMouseDown
        default: return .leftMouseDown
        }
    }

    private func upType(for button: CGMouseButton) -> CGEventType {
        switch button {
        case .right: return .rightMouseUp
        case .center: return .otherMouseUp
        default: return .leftMouseUp
        }
    }

    private func mouseEvent(_ type: CGEventType, point: CGPoint, button: CGMouseButton,
                            clickState: Int64) -> CGEvent? {
        guard let event = CGEvent(mouseEventSource: source, mouseType: type,
                                  mouseCursorPosition: point, mouseButton: button) else { return nil }
        if clickState > 0 {
            event.setIntegerValueField(.mouseEventClickState, value: clickState)
        }
        return event
    }

    // MARK: keyboard

    func press(key: String, modifiers: [String] = []) {
        let flags = modifierFlags(modifiers)
        if !modifiers.isEmpty, let modKey = modifierKeyCode(modifiers.first ?? "") {
            keyEvent(modKey, down: true, flags: flags)
        }
        if let code = keyCode(key) {
            keyEvent(code, down: true, flags: flags)
            keyEvent(code, down: false, flags: flags)
        }
        if !modifiers.isEmpty, let modKey = modifierKeyCode(modifiers.first ?? "") {
            keyEvent(modKey, down: false, flags: [])
        }
    }

    /// Types text as Unicode keystrokes in UTF-16 chunks that never split a surrogate pair.
    /// Used for fill after the node resolved an approved secret ticket.
    func typeText(_ text: String) {
        for chunk in TextChunker.chunkUTF16(text) {
            var chars = Array(chunk.utf16)
            if let down = CGEvent(keyboardEventSource: source, virtualKey: 0, keyDown: true) {
                down.keyboardSetUnicodeString(stringLength: chars.count, unicodeString: &chars)
                post(down)
            }
            if let up = CGEvent(keyboardEventSource: source, virtualKey: 0, keyDown: false) {
                up.keyboardSetUnicodeString(stringLength: chars.count, unicodeString: &chars)
                post(up)
            }
        }
    }

    func scroll(direction: String, amount: Int) {
        let delta = Int32(max(1, amount))
        let (dy, dx): (Int32, Int32) = {
            switch direction {
            case "up": return (delta, 0)
            case "down": return (-delta, 0)
            case "left": return (0, delta)
            case "right": return (0, -delta)
            default: return (delta, 0)
            }
        }()
        if let event = CGEvent(scrollWheelEvent2Source: source, units: .line, wheelCount: 2,
                               wheel1: dy, wheel2: dx, wheel3: 0) {
            event.setIntegerValueField(.scrollWheelEventIsContinuous, value: 0)
            post(event)
        }
    }

    // MARK: safe release

    /// Force-release every Agent-held modifier and mouse button. Called on preempt/close/crash/disconnect.
    func release(modifiers: [String], buttons: [String]) {
        for mod in modifiers {
            if let code = modifierKeyCode(mod) { keyEvent(code, down: false, flags: []) }
        }
        for button in buttons {
            let b: CGMouseButton = button == "right" ? .right : (button == "middle" || button == "center" ? .center : .left)
            post(mouseEvent(upType(for: b), point: currentPoint(), button: b, clickState: 0))
        }
    }

    // MARK: internals

    private func post(_ event: CGEvent?) {
        guard let event else { return }
        // Mark every synthesized event (including safe-release ups) so the session tap ignores its own input.
        event.setIntegerValueField(.eventSourceUserData, value: SyntheticEvent.marker)
        lock.lock()
        event.post(tap: .cghidEventTap)
        lock.unlock()
    }

    private func keyEvent(_ code: CGKeyCode, down: Bool, flags: CGEventFlags) {
        guard let event = CGEvent(keyboardEventSource: source, virtualKey: code, keyDown: down) else { return }
        event.flags = flags
        post(event)
    }

    private func modifierFlags(_ names: [String]) -> CGEventFlags {
        var flags: CGEventFlags = []
        for name in names {
            switch name.lowercased() {
            case "cmd", "command": flags.insert(.maskCommand)
            case "option", "alt": flags.insert(.maskAlternate)
            case "shift": flags.insert(.maskShift)
            case "ctrl", "control": flags.insert(.maskControl)
            default: break
            }
        }
        return flags
    }

    private func modifierKeyCode(_ name: String) -> CGKeyCode? {
        switch name.lowercased() {
        case "cmd", "command": return 55
        case "shift": return 56
        case "option", "alt": return 58
        case "ctrl", "control": return 59
        default: return nil
        }
    }

    private func keyCode(_ key: String) -> CGKeyCode? {
        let table: [String: CGKeyCode] = [
            "return": 36, "enter": 36, "tab": 48, "space": 49, "escape": 53, "esc": 53,
            "delete": 51, "backspace": 51, "forward_delete": 117,
            "up": 126, "down": 125, "left": 123, "right": 124,
            "home": 115, "end": 119, "pageup": 116, "pagedown": 121,
        ]
        if let code = table[key.lowercased()] { return code }
        if key.count == 1, let scalar = key.unicodeScalars.first {
            switch scalar {
            case "a": return 0; case "s": return 1; case "d": return 2; case "f": return 3
            case "h": return 4; case "g": return 5; case "z": return 6; case "x": return 7
            case "c": return 8; case "v": return 9; case "b": return 11; case "q": return 12
            case "w": return 13; case "e": return 14; case "r": return 15; case "y": return 16
            case "t": return 17; case "1": return 18; case "2": return 19; case "3": return 20
            case "4": return 21; case "6": return 22; case "5": return 23; case "=": return 24
            case "9": return 25; case "7": return 26; case "-": return 27; case "8": return 28
            case "0": return 29; case "]": return 30; case "o": return 31; case "u": return 32
            case "[": return 33; case "i": return 34; case "p": return 35; case "l": return 37
            case "j": return 38; case "'": return 39; case "k": return 40; case ";": return 41
            case "\\": return 42; case ",": return 43; case "/": return 44; case "n": return 45
            case "m": return 46; case ".": return 47; case "`": return 50
            default: return nil
            }
        }
        return nil
    }
}
#endif
