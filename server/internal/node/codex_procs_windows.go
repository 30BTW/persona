package node

import (
	"encoding/binary"
	"errors"
	"os"
	"slices"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/osproc"
)

// Codex on Windows has no ps, lsof or /proc to be found by (codex_discovery.go, codex_openfiles.go): its processes are
// read from the process table and their PEB (procs_windows.go), and what a process holds open from its own handle
// table. Nothing here starts a process; the scan runs every 30 seconds and again before a resume (codexHeldNow).

// scanCodexProcessesOS lists the codex.exe processes — Codex's native binary, which the CLI's npm shim (node) starts
// and the Codex App bundles as its app-server — with their command line and CODEX_HOME / HERDR_PANE_ID. ok is false when
// the process table could not be walked, or a codex.exe of this session could not be read: it may hold a rollout.
func scanCodexProcessesOS() ([]codexProcess, bool) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, false
	}
	defer windows.CloseHandle(snap)
	var out []codexProcess
	ok := true
	e := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		img := imageName(windows.UTF16ToString(e.ExeFile[:]))
		if img != "codex" && img != "chatgpt" {
			continue
		}
		p, rerr := readWinProc(e.ProcessID, []string{"CODEX_HOME", herdrPaneEnv, herdrCorePaneEnv, ternPaneEnv, orcaTerminalHandleEnv, orcaPaneEnv, orcaLegacyPaneEnv})
		if rerr != nil {
			if unreadableHere(int(e.ProcessID)) {
				ok = false
			}
			continue
		}
		argv := p.argv
		if img == "codex" && (len(argv) == 0 || progName(argv[0]) != "codex") {
			// The image is codex.exe whatever its command line calls it.
			argv = append([]string{"codex.exe"}, argv[min(len(argv), 1):]...)
		}
		if cp, isCodex := codexProcessArgs(int(e.ProcessID), argv, envListing(p.env)); isCodex && (img == "codex" || cp.desktop) {
			out = append(out, cp)
		}
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return out, false
	}
	slices.SortFunc(out, func(a, b codexProcess) int { return a.pid - b.pid })
	return out, ok
}

// unreadableHere: a process that could not be read still runs in this logon session (an elevated one of this user's,
// say). One that has exited, or runs in another session (another user's, a service), holds none of this user's
// rollouts.
func unreadableHere(pid int) bool {
	if !osproc.Alive(pid) {
		return false
	}
	var mine, theirs uint32
	if windows.ProcessIdToSessionId(uint32(os.Getpid()), &mine) != nil || windows.ProcessIdToSessionId(uint32(pid), &theirs) != nil {
		return true
	}
	return mine == theirs
}

// scanOpenRolloutsOS lists the rollouts each process has open: the disk files among its handles (duplicated into this
// process for a moment, nothing read from them) whose names are rollouts. ok is false when a process still running
// could not be read. A Codex has a few hundred handles; one process takes a few milliseconds. Asking each rollout who
// holds it (FileProcessIdsUsingFileInformation, the Restart Manager) took 40 ms per file, seconds for a home.
func scanOpenRolloutsOS(processes []codexProcess) (map[int][]string, bool) {
	out := map[int][]string{}
	ok := true
	fileType := fileObjectType()
	for _, p := range processes {
		if p.pid <= 0 {
			continue
		}
		paths, err := openRolloutsOf(uint32(p.pid), fileType)
		if err != nil {
			if unreadableHere(p.pid) {
				ok = false
			}
			continue
		}
		if len(paths) > 0 {
			out[p.pid] = paths
		}
	}
	return out, ok
}

// openRolloutsOf is the rollouts among the files the process pid has open. Only handles of fileType (the kernel's
// File objects; 0 when unknown: all) are looked at, and of those only disk files are asked their name: asking a pipe
// its name can hang behind a read waiting on it, asking its type does not.
func openRolloutsOf(pid uint32, fileType uint32) ([]string, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_INFORMATION|windows.PROCESS_DUP_HANDLE, false, pid)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(h)
	handles, err := processHandles(h)
	if err != nil {
		return nil, err
	}
	self := windows.CurrentProcess()
	var out []string
	for _, e := range handles {
		if fileType != 0 && e.objectType != fileType {
			continue
		}
		var dup windows.Handle
		if windows.DuplicateHandle(h, e.handle, self, &dup, 0, false, windows.DUPLICATE_SAME_ACCESS) != nil {
			continue
		}
		if t, err := windows.GetFileType(dup); err == nil && t == windows.FILE_TYPE_DISK {
			if p := localws.FinalPath(dup); codexhistory.RolloutIDPattern.MatchString(p) {
				out = append(out, p)
			}
		}
		windows.CloseHandle(dup)
	}
	return out, nil
}

// processHandle is one entry of a process's handle table (PROCESS_HANDLE_TABLE_ENTRY_INFO).
type processHandle struct {
	handle     windows.Handle
	objectType uint32
}

// processHandleEntry lays out PROCESS_HANDLE_TABLE_ENTRY_INFO for its offsets; entries are read as bytes.
type processHandleEntry struct {
	HandleValue      uintptr
	HandleCount      uintptr
	PointerCount     uintptr
	GrantedAccess    uint32
	ObjectTypeIndex  uint32
	HandleAttributes uint32
	Reserved         uint32
}

// maxHandleTable caps the handle table read from one process.
const maxHandleTable = 16 << 20

// processHandles lists the process's handles (ProcessHandleInformation: a count, a reserved word, then the entries).
func processHandles(h windows.Handle) ([]processHandle, error) {
	size := uint32(64 << 10)
	for {
		buf := make([]byte, size)
		var need uint32
		err := windows.NtQueryInformationProcess(h, windows.ProcessHandleInformation, unsafe.Pointer(&buf[0]), size, &need)
		if errors.Is(err, windows.STATUS_INFO_LENGTH_MISMATCH) && size < maxHandleTable {
			size = min(max(need, size*2), maxHandleTable)
			continue
		}
		if err != nil {
			return nil, err
		}
		var e processHandleEntry
		word0 := unsafe.Sizeof(uintptr(0))
		step := unsafe.Sizeof(e)
		n := hostproc.WinWord(buf, 0)
		var out []processHandle
		for i := uintptr(0); i < n; i++ {
			at := 2*word0 + i*step
			if at+step > uintptr(len(buf)) {
				break
			}
			out = append(out, processHandle{
				handle:     windows.Handle(hostproc.WinWord(buf, at+unsafe.Offsetof(e.HandleValue))),
				objectType: binary.LittleEndian.Uint32(buf[at+unsafe.Offsetof(e.ObjectTypeIndex):]),
			})
		}
		return out, nil
	}
}

// fileObjectType is the kernel's object type number for File objects, from a handle of this process to NUL; 0 when it
// cannot be told (then every handle is looked at).
var fileObjectType = sync.OnceValue(func() uint32 {
	f, err := os.Open(os.DevNull)
	if err != nil {
		return 0
	}
	defer f.Close()
	handles, err := processHandles(windows.CurrentProcess())
	if err != nil {
		return 0
	}
	for _, e := range handles {
		if uintptr(e.handle) == f.Fd() {
			return e.objectType
		}
	}
	return 0
})
