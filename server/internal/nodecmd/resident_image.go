package nodecmd

import (
	"errors"
	"fmt"
	"os"
	"runtime"

	"github.com/nwverse/persona/server/internal/node"
)

// Keep the open file through drain, acknowledgement and exec. A deployment
// publishes by rename. Reopening the install path after closing the listener
// would let a later deployment substitute an unchecked executable.
type residentImage struct {
	file   *os.File
	info   os.FileInfo
	path   string
	script bool
}

func openResidentImage(path string) (*residentImage, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	image := &residentImage{file: f, info: info, path: path}
	if runtime.GOOS == "linux" {
		var magic [2]byte
		if info.Size() >= 2 {
			if _, err := f.ReadAt(magic[:], 0); err != nil {
				f.Close()
				return nil, err
			}
			image.script = string(magic[:]) == "#!"
		}
		// The preflight child can reopen its parent's descriptor even though
		// it is close-on-exec. Keep the original argv for the real exec.
		image.path = fmt.Sprintf("/proc/%d/fd/%d", os.Getpid(), f.Fd())
	}
	return image, nil
}

func (i *residentImage) validate() error {
	info, err := os.Stat(i.file.Name())
	if err != nil {
		return err
	}
	if !os.SameFile(info, i.info) || !info.ModTime().Equal(i.info.ModTime()) || info.Size() != i.info.Size() || info.Mode() != i.info.Mode() {
		return errors.New("resident executable changed during handover")
	}
	return nil
}

type residentExec struct {
	files *node.ResidentFiles
	image *residentImage
}

func (e *residentExec) Close() {
	if e == nil {
		return
	}
	if e.files != nil {
		e.files.Close()
	}
	if e.image != nil {
		e.image.file.Close()
	}
}

func (e *residentExec) exec() error {
	if runtime.GOOS != "linux" {
		if err := e.image.validate(); err != nil {
			return err
		}
	}
	// A shebang interpreter opens the script after exec has closed
	// CLOEXEC files. Native binaries never inherit the image file.
	if e.image.script {
		return e.files.Exec(e.image.path, os.Args, os.Environ(), e.image.file)
	}
	return e.files.Exec(e.image.path, os.Args, os.Environ())
}
