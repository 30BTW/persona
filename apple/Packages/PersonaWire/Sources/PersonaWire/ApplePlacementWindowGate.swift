import Foundation

/// Window-width gating for controls that only exist on iPad or an expanded iPhone Duo.
///
/// The settings page can be laid out in a narrow split column even when the window is wide, so
/// the local horizontal size class alone is not enough. `duoRegularWindow` is the app's
/// window-level signal (see `DuoMasterDetail`/`SplitNavigation`).
public enum ApplePlacementWindowGate {
    /// A window is regular when its local size class is regular or it is an unfolded Duo whose
    /// window is regular; the latter can report compact inside a narrow column.
    public static func isWide(localHorizontalSizeClassRegular: Bool, duoRegularWindow: Bool) -> Bool {
        localHorizontalSizeClassRegular || duoRegularWindow
    }

    /// Whether a settings row should be listed for the current window.
    ///
    /// Entries in `regularOnlyIDs` are hidden on a compact window (ordinary iPhone, folded Duo);
    /// all other entries are listed regardless of width.
    public static func shows(id: String, regularOnlyIDs: Set<String>,
                             localHorizontalSizeClassRegular: Bool, duoRegularWindow: Bool) -> Bool {
        guard regularOnlyIDs.contains(id) else { return true }
        return isWide(localHorizontalSizeClassRegular: localHorizontalSizeClassRegular,
                      duoRegularWindow: duoRegularWindow)
    }
}
