package node

import (
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"golang.org/x/sys/windows"
)

// errIncompleteWinProcRead marks a process whose PEB or command line could not be read whole.
var errIncompleteWinProcRead = errors.New("incomplete Windows process read")

// winProc preserves the root field layout read by out-of-slice Windows callers and re-exec tests;
// the PEB reading and parsing implementation lives in agentexec/termhost/hostproc.
type winProc struct {
	pid, ppid   int
	name        string
	argv        []string
	cwd         string
	start       time.Time
	env         map[string]string
	envComplete bool
}

func fromHostWinProc(p hostproc.WinProc) winProc {
	return winProc{
		pid:         p.PID(),
		ppid:        p.PPID(),
		name:        p.Name(),
		argv:        p.Argv(),
		cwd:         p.Cwd(),
		start:       p.Start(),
		env:         p.Env(),
		envComplete: p.EnvComplete(),
	}
}

func wrapIncompleteWinProcErr(err error) error {
	if errors.Is(err, hostproc.ErrIncompleteWinProcRead) {
		return fmt.Errorf("%w: %v", errIncompleteWinProcRead, err)
	}
	return err
}

func listWinProcs(want func(name string) bool, keys ...string) (procs []winProc, parents map[int]int, err error) {
	procs, parents, _, err = listWinProcsChecked(want, keys...)
	return procs, parents, err
}

func listWinProcsChecked(want func(name string) bool, keys ...string) (procs []winProc, parents map[int]int, complete bool, err error) {
	raw, parents, complete, err := hostproc.ListWinProcsChecked(want, hostproc.HereProcessReadable, keys...)
	if err != nil {
		return nil, nil, false, wrapIncompleteWinProcErr(err)
	}
	procs = make([]winProc, len(raw))
	for i, p := range raw {
		procs[i] = fromHostWinProc(p)
	}
	return procs, parents, complete, nil
}

func progName(argv0 string) string { return winProgName(argv0) }

func imageName(path string) string { return hostproc.ImageName(path) }

func readWinProc(pid uint32, keys []string) (winProc, error) {
	p, err := hostproc.ReadWinProc(pid, keys)
	if err != nil {
		return winProc{}, wrapIncompleteWinProcErr(err)
	}
	return fromHostWinProc(p), nil
}

func parseWinCommandLine(commandLine string) ([]string, error) {
	argv, err := hostproc.ParseWinCommandLine(commandLine)
	return argv, wrapIncompleteWinProcErr(err)
}

func readMemWith(read func(windows.Handle, uintptr, *byte, uintptr, *uintptr) error,
	h windows.Handle, addr, n uintptr) ([]byte, error) {
	buf, err := hostproc.ReadMemWith(read, h, addr, n)
	return buf, wrapIncompleteWinProcErr(err)
}

func readUnicodeStringWith(read func(uintptr, uintptr) ([]byte, error), b []byte, off uintptr) (string, error) {
	s, err := hostproc.ReadUnicodeStringWith(read, b, off)
	return s, wrapIncompleteWinProcErr(err)
}

func pickEnv(block string, keys []string) map[string]string { return hostproc.PickEnv(block, keys) }

func trimDirSep(dir string) string { return hostproc.TrimDirSep(dir) }
