package persona.platform.phonetools.control.shell;

// Optional resident uid-2000 shell channel foundation for Android remote screen control.
// PR-1 establishes pairing, connection, handoff, and identity/capability probing;
// background virtual display and input injection methods are added incrementally in PR-2.
interface IPhoneControlShell {
    int[] identity() = 1;
    String capabilities() = 2;
    void releaseAll() = 3;
    void destroy() = 4;
}
