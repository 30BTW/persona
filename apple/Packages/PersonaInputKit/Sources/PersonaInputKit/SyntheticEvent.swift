import Foundation

/// Marks HID events synthesized by Persona Input itself so its own event tap can ignore them.
///
/// A same-process `CGEvent.post` re-enters the `.cgSessionEventTap`; without this marker the Agent's first
/// synthesized action would look like physical human input and immediately preempt the lease.
public enum SyntheticEvent {
    /// "PRSN" / "INPT" packed into a 64-bit user-data field.
    public static let marker: Int64 = 0x5052534E_494E5054

    /// True when the event's `eventSourceUserData` carries Persona Input's marker. A zero or external value is
    /// treated as genuine human input and must trigger preemption.
    public static func isSynthetic(userData: Int64) -> Bool {
        userData == marker
    }
}
