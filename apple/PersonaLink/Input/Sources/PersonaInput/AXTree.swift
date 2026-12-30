import Foundation
import PersonaInputKit
#if os(macOS)
import ApplicationServices

/// macOS adapter: reads AXUIElement attributes into platform-independent descriptors and lets the pure
/// `ControlTreeBuilder` produce the wire tree. It also keeps a ref -> element index for focus/press.
enum AXTreeBuilder {
    struct Result {
        let tree: ControlTree
        let index: [String: AXUIElement]
    }

    /// Builds the accessibility tree for a resolved running process. A non-positive pid cannot identify an
    /// application, so it fails safely by returning nil instead of creating an AX element for pid 0.
    static func build(app: String?, pid: Int, windowID: Int?) -> Result? {
        guard pid > 0, let processID = Int32(exactly: pid) else { return nil }
        let application = AXUIElementCreateApplication(processID)
        let window = resolveWindow(application, windowID: windowID)
        let root = window ?? application

        var index: [String: AXUIElement] = [:]
        var path: [Int] = []
        let descriptor = descriptor(for: root, pid: pid, path: &path, index: &index)
        let tree = ControlTreeBuilder.build(app: app, pid: pid, windowID: windowID, root: descriptor)
        return Result(tree: tree, index: index)
    }

    /// Match an explicit window id (AXWindowNumber); fall back to the focused window, then the app element.
    /// The canonical `kAXWindowsAttribute` list is checked first, falling back to `AXChildren` when absent.
    private static func resolveWindow(_ app: AXUIElement, windowID: Int?) -> AXUIElement? {
        if let windowID, windowID != 0 {
            let windows = windowElements(app) ?? childElements(app) ?? []
            for window in windows {
                if let number = numberAttribute(window, "AXWindowNumber"),
                   number.intValue == windowID {
                    return window
                }
            }
        }
        return focusedWindow(app)
    }

    private static func windowElements(_ app: AXUIElement) -> [AXUIElement]? {
        var value: CFTypeRef?
        guard AXUIElementCopyAttributeValue(app, kAXWindowsAttribute as CFString, &value) == .success,
              let array = value as? [AXUIElement], !array.isEmpty else { return nil }
        return array
    }

    private static func focusedWindow(_ app: AXUIElement) -> AXUIElement? {
        var value: CFTypeRef?
        guard AXUIElementCopyAttributeValue(app, kAXFocusedWindowAttribute as CFString, &value) == .success,
              let window = value else { return nil }
        guard CFGetTypeID(window) == AXUIElementGetTypeID() else { return nil }
        return unsafeDowncast(window, to: AXUIElement.self)
    }

    private static func descriptor(for element: AXUIElement, pid: Int, path: inout [Int],
                                   index: inout [String: AXUIElement]) -> AXNodeDescriptor {
        let role = stringAttribute(element, kAXRoleAttribute) ?? "AXUnknown"
        let subrole = stringAttribute(element, kAXSubroleAttribute)
        let identifier = stringAttribute(element, kAXIdentifierAttribute)
        let title = stringAttribute(element, kAXTitleAttribute)
        let help = stringAttribute(element, kAXHelpAttribute)
        let enabled = boolAttribute(element, kAXEnabledAttribute) ?? true
        let focused = boolAttribute(element, kAXFocusedAttribute) ?? false
        let secure = SensitiveField.isSecure(role: role, subrole: subrole,
                                            title: title, identifier: identifier)
        let bounds = bounds(element)
        let x = bounds?.x ?? 0
        let y = bounds?.y ?? 0
        let width = bounds?.width ?? 0
        let height = bounds?.height ?? 0

        let ref = ElementRef.make(pid: pid, path: path, role: role, identifier: identifier)
        index[ref] = element

        let children = childElements(element) ?? []
        var descriptors: [AXNodeDescriptor] = []
        for (i, child) in children.enumerated() {
            var childPath = path + [i]
            descriptors.append(descriptor(for: child, pid: pid, path: &childPath, index: &index))
        }

        return AXNodeDescriptor(
            role: role,
            subrole: subrole,
            title: title,
            identifier: identifier,
            help: help,
            enabled: enabled,
            focused: focused,
            secure: secure,
            x: x,
            y: y,
            width: width,
            height: height,
            children: descriptors)
    }

    /// Focus or press the element for a stable ref. Returns true when an AX action was performed.
    static func activate(ref: String, index: [String: AXUIElement]) -> Bool {
        guard let element = index[ref] else { return false }
        var actions: CFArray?
        guard AXUIElementCopyActionNames(element, &actions) == .success,
              let names = actions as? [String] else {
            return setFocused(element)
        }
        if names.contains(kAXPressAction as String),
           AXUIElementPerformAction(element, kAXPressAction as CFString) == .success {
            return true
        }
        return setFocused(element)
    }

    private static func setFocused(_ element: AXUIElement) -> Bool {
        AXUIElementSetAttributeValue(element, kAXFocusedAttribute as CFString, kCFBooleanTrue) == .success
    }

    private static func numberAttribute(_ element: AXUIElement, _ name: String) -> NSNumber? {
        var value: CFTypeRef?
        guard AXUIElementCopyAttributeValue(element, name as CFString, &value) == .success else { return nil }
        return value as? NSNumber
    }

    private static func stringAttribute(_ element: AXUIElement, _ name: String) -> String? {
        var value: CFTypeRef?
        guard AXUIElementCopyAttributeValue(element, name as CFString, &value) == .success,
              let value else { return nil }
        return value as? String
    }

    private static func boolAttribute(_ element: AXUIElement, _ name: String) -> Bool? {
        var value: CFTypeRef?
        guard AXUIElementCopyAttributeValue(element, name as CFString, &value) == .success,
              let number = value as? NSNumber else { return nil }
        return number.boolValue
    }

    private static func bounds(_ element: AXUIElement) -> (x: Int, y: Int, width: Int, height: Int)? {
        var positionRef: CFTypeRef?
        var sizeRef: CFTypeRef?
        guard AXUIElementCopyAttributeValue(element, kAXPositionAttribute as CFString, &positionRef) == .success,
              AXUIElementCopyAttributeValue(element, kAXSizeAttribute as CFString, &sizeRef) == .success,
              let positionRef, let sizeRef,
              CFGetTypeID(positionRef) == AXValueGetTypeID(),
              CFGetTypeID(sizeRef) == AXValueGetTypeID() else { return nil }
        let positionValue = unsafeDowncast(positionRef, to: AXValue.self)
        let sizeValue = unsafeDowncast(sizeRef, to: AXValue.self)
        var point = CGPoint.zero
        var sizeValueSize = CGSize.zero
        guard AXValueGetValue(positionValue, .cgPoint, &point),
              AXValueGetValue(sizeValue, .cgSize, &sizeValueSize) else { return nil }
        return (Int(point.x), Int(point.y), Int(sizeValueSize.width), Int(sizeValueSize.height))
    }

    private static func childElements(_ element: AXUIElement) -> [AXUIElement]? {
        var value: CFTypeRef?
        guard AXUIElementCopyAttributeValue(element, kAXChildrenAttribute as CFString, &value) == .success,
              let array = value as? [AXUIElement] else { return nil }
        return array
    }
}
#endif
