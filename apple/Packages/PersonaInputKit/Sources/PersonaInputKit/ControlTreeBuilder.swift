import Foundation

/// A platform-independent description of one accessibility node. The macOS AX adapter builds these from
/// `AXUIElement`; the pure builder turns them into the compact wire tree so the traversal can be unit tested
/// with fake multi-level children without AppKit/ApplicationServices.
public struct AXNodeDescriptor: Sendable {
    public var role: String
    public var subrole: String?
    public var title: String?
    public var identifier: String?
    public var help: String?
    public var enabled: Bool
    public var focused: Bool
    public var secure: Bool
    public var x: Int
    public var y: Int
    public var width: Int
    public var height: Int
    public var children: [AXNodeDescriptor]

    public init(role: String, subrole: String? = nil, title: String? = nil,
                identifier: String? = nil, help: String? = nil,
                enabled: Bool = true, focused: Bool = false, secure: Bool = false,
                x: Int = 0, y: Int = 0, width: Int = 0, height: Int = 0,
                children: [AXNodeDescriptor] = []) {
        self.role = role; self.subrole = subrole; self.title = title
        self.identifier = identifier; self.help = help
        self.enabled = enabled; self.focused = focused; self.secure = secure
        self.x = x; self.y = y; self.width = width; self.height = height; self.children = children
    }
}

/// Sensitive-field recognition across role, subrole and label/identifier. The wire tree never carries a field
/// value, but titles/help text of secure inputs are redacted as well.
public enum SensitiveField {
    static let secureRoles: Set<String> = [
        "AXSecureTextField", "AXSecurePasswordField", "AXPasswordTextField",
        "AXSecureTextArea", "AXSecureComboBox",
    ]
    static let secretWords = ["password", "passcode", "passwd", "secret", "token", "credential",
                              "\u{5bc6}\u{7801}", "\u{53e3}\u{4ee4}"]

    public static func isSecure(role: String, subrole: String?, title: String?, identifier: String?) -> Bool {
        if secureRoles.contains(role) || (subrole.map { secureRoles.contains($0) } ?? false) {
            return true
        }
        let haystack = [title, identifier, subrole]
            .compactMap { $0?.lowercased() }
            .joined(separator: " ")
        return secretWords.contains { haystack.contains($0) }
    }
}

public enum ControlTreeBuilder {
    public static let maxNodes = 600
    public static let maxDepth = 12

    private struct Entry {
        let node: AXNodeDescriptor
        let path: [Int]
        let ref: String
    }

    /// Builds the trimmed tree with a breadth-first traversal. The window root is always `elements[0]`,
    /// `rootRef` points at it, and every emitted `childRef` resolves to an emitted node. `truncated` is true
    /// when the depth or node cap cut the traversal.
    public static func build(app: String?, pid: Int, windowID: Int?, revision: Int64? = nil,
                             root: AXNodeDescriptor) -> ControlTree {
        var entries: [Entry] = []
        var seen = Set<String>()
        var queue: [(node: AXNodeDescriptor, path: [Int])] = [(root, [])]
        var truncated = false

        while let first = queue.first {
            queue.removeFirst()
            let depth = first.path.count
            if depth > maxDepth {
                truncated = true
                continue
            }
            if entries.count >= maxNodes {
                truncated = true
                break
            }
            let ref = ElementRef.make(pid: pid, path: first.path,
                                       role: first.node.role, identifier: first.node.identifier)
            if seen.contains(ref) { continue }
            seen.insert(ref)
            entries.append(Entry(node: first.node, path: first.path, ref: ref))

            if depth < maxDepth {
                for (index, child) in first.node.children.enumerated() {
                    queue.append((child, first.path + [index]))
                }
            } else if !first.node.children.isEmpty {
                truncated = true
            }
        }

        let outputRefs = Set(entries.map(\.ref))
        var elements: [ControlElement] = []
        for entry in entries {
            let sensitive = entry.node.secure || SensitiveField.isSecure(
                role: entry.node.role, subrole: entry.node.subrole,
                title: entry.node.title, identifier: entry.node.identifier)
            let childRefs = entry.node.children.enumerated().compactMap { index, child -> String? in
                let childPath = entry.path + [index]
                let childRef = ElementRef.make(pid: pid, path: childPath,
                                                 role: child.role, identifier: child.identifier)
                return outputRefs.contains(childRef) ? childRef : nil
            }
            elements.append(ControlElement(
                ref: entry.ref, role: entry.node.role,
                title: sensitive ? nil : entry.node.title,
                identifier: entry.node.identifier,
                help: sensitive ? nil : entry.node.help,
                enabled: entry.node.enabled, focused: entry.node.focused, secure: sensitive,
                x: entry.node.x, y: entry.node.y,
                width: entry.node.width, height: entry.node.height,
                children: childRefs))
        }

        let resolvedRevision = revision ?? contentRevision(elements)
        return ControlTree(app: app, pid: pid, windowID: windowID, revision: resolvedRevision,
                           rootRef: elements.first?.ref, elements: elements,
                           truncated: truncated)
    }

    /// FNV-1a 64 over canonical element content, clamped to a positive Int64 so revisions stay comparable.
    public static func contentRevision(_ elements: [ControlElement]) -> Int64 {
        var hash: UInt64 = 0xcbf29ce484222325
        let prime: UInt64 = 0x100000001b3
        func fold(_ text: String) {
            for byte in text.utf8 {
                hash ^= UInt64(byte)
                hash &*= prime
            }
            hash ^= 0x1f
            hash &*= prime
        }
        for e in elements {
            fold(e.ref); fold(e.role); fold(e.title ?? ""); fold(e.identifier ?? "")
            fold("\(e.x),\(e.y),\(e.width),\(e.height)")
        }
        return Int64(hash & 0x7fffffffffffffff)
    }
}
