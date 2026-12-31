package machineops

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const workDirSettingMaxBytes = 4 << 10

type workDirSettingPayload struct {
	Path string `json:"path"`
}

func workDirSettingPath(effState string) string {
	return filepath.Join(effState, identity.WorkDirSettingFile)
}

func readWorkDirSettingFile(effState string) (path string, exists bool, errCode proto.WorkDirErrorCode, err error) {
	cfgPath := workDirSettingPath(effState)
	st, err := os.Lstat(cfgPath)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, "", nil
	}
	if err != nil {
		return "", true, proto.WorkDirErrInvalidConfig, fmt.Errorf("%w: cannot stat %s: %v", identity.ErrWorkDirInvalid, identity.WorkDirSettingFile, err)
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
		return "", true, proto.WorkDirErrInvalidConfig, fmt.Errorf("%w: %s must be a regular file", identity.ErrWorkDirInvalid, identity.WorkDirSettingFile)
	}
	if st.Size() > workDirSettingMaxBytes {
		return "", true, proto.WorkDirErrInvalidConfig, fmt.Errorf("%w: %s exceeds %d bytes", identity.ErrWorkDirInvalid, identity.WorkDirSettingFile, workDirSettingMaxBytes)
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		return "", true, proto.WorkDirErrInvalidConfig, fmt.Errorf("%w: cannot read %s: %v", identity.ErrWorkDirInvalid, identity.WorkDirSettingFile, err)
	}
	if runtime.GOOS != "windows" && st.Mode().Perm()&0o022 != 0 {
		return extractWorkDirSettingPath(raw), true, proto.WorkDirErrInvalidConfig, fmt.Errorf("%w: %s must not be group- or world-writable", identity.ErrWorkDirInvalid, identity.WorkDirSettingFile)
	}
	payload, trailing, err := decodeWorkDirSetting(raw)
	if err != nil {
		return extractWorkDirSettingPath(raw), true, proto.WorkDirErrInvalidConfig, fmt.Errorf("%w: invalid %s JSON: %v", identity.ErrWorkDirInvalid, identity.WorkDirSettingFile, err)
	}
	if trailing {
		return payload.Path, true, proto.WorkDirErrInvalidConfig, fmt.Errorf("%w: trailing data in %s", identity.ErrWorkDirInvalid, identity.WorkDirSettingFile)
	}
	return payload.Path, true, "", nil
}

func decodeWorkDirSetting(raw []byte) (payload workDirSettingPayload, trailing bool, err error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&payload); err != nil {
		return workDirSettingPayload{}, false, err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return payload, true, nil
	}
	return payload, false, nil
}

// extractWorkDirSettingPath makes a bounded best-effort read of the configured
// path from a rejected setting file (for example a permissive mode, trailing
// data, or an unknown field) so path and storage guards retain the raw root
// instead of forgetting it. It only inspects the already-read bytes, and the
// caller restricts the read to a bounded regular non-symlink file.
func extractWorkDirSettingPath(raw []byte) string {
	var payload workDirSettingPayload
	if err := json.NewDecoder(bytes.NewReader(raw)).Decode(&payload); err != nil {
		return ""
	}
	return payload.Path
}

func validateSettingWorkDir(raw, home, effState string, requireEmptyOrMarked, requireMarker bool, offLimits func(string) error) (string, proto.WorkDirErrorCode, error) {
	if identity.IsUNCWorkDirPath(raw) {
		return "", proto.WorkDirErrUNCNotAllowed, fmt.Errorf("%w: UNC paths are not allowed for the work directory setting", identity.ErrWorkDirInvalid)
	}
	clean, err := identity.ValidateWorkDirPathWithResolver(raw, home, effState, localpath.EvalExistingPrefix)
	if err != nil {
		return "", proto.WorkDirErrInvalidPath, err
	}
	if offLimits != nil {
		if offLimits(clean) != nil {
			return "", proto.WorkDirErrInvalidPath, fmt.Errorf("%w: path is off-limits", identity.ErrWorkDirInvalid)
		}
		if real := localpath.EvalExistingPrefix(clean); real != "" && foldPath(real) != foldPath(clean) {
			if offLimits(real) != nil {
				return "", proto.WorkDirErrInvalidPath, fmt.Errorf("%w: resolved path is off-limits", identity.ErrWorkDirInvalid)
			}
		}
	}
	st, err := os.Lstat(clean)
	if errors.Is(err, os.ErrNotExist) {
		return "", proto.WorkDirErrNotFound, fmt.Errorf("%w: directory does not exist", identity.ErrWorkDirInvalid)
	}
	if err != nil {
		return "", proto.WorkDirErrInvalidPath, fmt.Errorf("%w: cannot inspect directory: %v", identity.ErrWorkDirInvalid, err)
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return "", proto.WorkDirErrInvalidPath, fmt.Errorf("%w: symbolic link is not allowed", identity.ErrWorkDirInvalid)
	}
	if runtime.GOOS == "windows" && st.Mode()&fs.ModeIrregular != 0 {
		if _, rerr := os.Readlink(clean); rerr == nil {
			return "", proto.WorkDirErrInvalidPath, fmt.Errorf("%w: directory junction or reparse point is not allowed", identity.ErrWorkDirInvalid)
		} else if !errors.Is(rerr, fs.ErrNotExist) || !st.IsDir() {
			return "", proto.WorkDirErrInvalidPath, fmt.Errorf("%w: unsafe reparse point", identity.ErrWorkDirInvalid)
		}
	}
	if !st.IsDir() {
		return "", proto.WorkDirErrNotDirectory, fmt.Errorf("%w: path is not a directory", identity.ErrWorkDirInvalid)
	}
	if requireMarker {
		if code, err := checkMarkerPresent(clean); err != nil {
			return "", code, err
		}
	} else if requireEmptyOrMarked {
		if code, err := checkTargetEmptyOrMarked(clean); err != nil {
			return "", code, err
		}
	}
	return clean, "", nil
}

func checkMarkerPresent(dir string) (proto.WorkDirErrorCode, error) {
	markerPath := filepath.Join(dir, identity.WorkDirMarkerFile)
	mst, err := os.Lstat(markerPath)
	if err != nil {
		return proto.WorkDirErrNotEmpty, fmt.Errorf("%w: missing %s marker", identity.ErrWorkDirInvalid, identity.WorkDirMarkerFile)
	}
	if mst.Mode()&os.ModeSymlink != 0 || !mst.Mode().IsRegular() {
		return proto.WorkDirErrNotEmpty, fmt.Errorf("%w: %s is not a regular file", identity.ErrWorkDirInvalid, identity.WorkDirMarkerFile)
	}
	return "", nil
}

func checkTargetEmptyOrMarked(dir string) (proto.WorkDirErrorCode, error) {
	markerPath := filepath.Join(dir, identity.WorkDirMarkerFile)
	markerValid := false
	if mst, err := os.Lstat(markerPath); err == nil {
		if mst.Mode()&os.ModeSymlink != 0 || !mst.Mode().IsRegular() {
			return proto.WorkDirErrNotEmpty, fmt.Errorf("%w: %s is not a regular file", identity.ErrWorkDirInvalid, identity.WorkDirMarkerFile)
		}
		markerValid = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return proto.WorkDirErrInvalidPath, fmt.Errorf("%w: cannot inspect marker: %v", identity.ErrWorkDirInvalid, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return proto.WorkDirErrInvalidPath, fmt.Errorf("%w: cannot read directory: %v", identity.ErrWorkDirInvalid, err)
	}
	if len(entries) > 0 && !markerValid {
		return proto.WorkDirErrNotEmpty, fmt.Errorf("%w: directory is not empty and lacks %s", identity.ErrWorkDirInvalid, identity.WorkDirMarkerFile)
	}
	return "", nil
}

func writeAtomicFile0600(dst string, data []byte) error {
	dir := filepath.Dir(dst)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(dst)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func workDirRPCErr(code proto.WorkDirErrorCode, err error) error {
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	return &rpc.Error{Code: string(code), Message: msg}
}

// GetWorkDir returns this node's effective work root, any pending value saved in
// <state>/work-dir.json that differs from effective, the active source, and any
// error code. It never mutates the cached startup resolution.
func (r *WorkRoots) GetWorkDir(home, stateDir string) proto.MachineWorkDirState {
	r.init(home, stateDir)
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.getWorkDirLocked(home, stateDir)
}

func (r *WorkRoots) getWorkDirLocked(home, stateDir string) proto.MachineWorkDirState {
	effState := effectiveStateDir(stateDir, identity.DataDir(home))
	effective := effState
	if r.source == proto.WorkDirSourceSetting && r.err != nil {
		effective = ""
	} else if r.dir != "" {
		effective = r.dir
	}
	st := proto.MachineWorkDirState{
		Effective: effective,
		Source:    r.source,
		ErrorCode: r.errCode,
	}
	if r.source == proto.WorkDirSourceEnvironment {
		return st
	}
	saved, exists, errCode, err := readWorkDirSettingFile(effState)
	if err != nil {
		st.ErrorCode = errCode
		return st
	}
	if !exists || saved == "" {
		if r.err != nil || foldPath(effState) != foldPath(effective) {
			st.Pending = effState
		}
		return st
	}
	if strings.TrimSpace(saved) != saved || identity.IsUNCWorkDirPath(saved) {
		st.ErrorCode = proto.WorkDirErrInvalidConfig
		return st
	}
	clean := filepath.Clean(saved)
	if r.err != nil && r.raw != "" && foldPath(clean) == foldPath(r.raw) {
		return st
	}
	validated, vCode, verr := validateSettingWorkDir(saved, home, effState, false, true, nil)
	if verr != nil {
		if st.ErrorCode == "" {
			st.ErrorCode = vCode
		}
		return st
	}
	if r.err != nil || foldPath(validated) != foldPath(effective) {
		st.Pending = validated
	}
	return st
}

// SetWorkDir validates rawPath on the node, writes .persona-work-root (0600) in
// the target directory, and atomically updates <state>/work-dir.json (0600).
// An empty rawPath resets the node to its default state directory by removing
// work-dir.json. Changes never take effect live; the node returns the updated
// state with Pending set for the next restart.
func (r *WorkRoots) SetWorkDir(home, stateDir, rawPath string, offLimits func(string) error) (proto.MachineWorkDirState, error) {
	r.init(home, stateDir)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.rawSet {
		return proto.MachineWorkDirState{}, workDirRPCErr(proto.WorkDirErrEnvOverride, errors.New("PERSONA_WORK_DIR environment variable overrides the work directory setting"))
	}
	effState := effectiveStateDir(stateDir, identity.DataDir(home))
	cfgPath := workDirSettingPath(effState)
	if rawPath == "" {
		if err := os.Remove(cfgPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return proto.MachineWorkDirState{}, workDirRPCErr(proto.WorkDirErrWriteFailed, fmt.Errorf("remove %s: %w", identity.WorkDirSettingFile, err))
		}
		return r.getWorkDirLocked(home, stateDir), nil
	}
	clean, errCode, err := validateSettingWorkDir(rawPath, home, effState, true, false, offLimits)
	if err != nil {
		return proto.MachineWorkDirState{}, workDirRPCErr(errCode, err)
	}
	markerPath := filepath.Join(clean, identity.WorkDirMarkerFile)
	if _, err := os.Lstat(markerPath); errors.Is(err, os.ErrNotExist) {
		if err := writeAtomicFile0600(markerPath, []byte("persona-work-root\n")); err != nil {
			return proto.MachineWorkDirState{}, workDirRPCErr(proto.WorkDirErrWriteFailed, fmt.Errorf("write %s: %w", identity.WorkDirMarkerFile, err))
		}
	} else if err != nil {
		return proto.MachineWorkDirState{}, workDirRPCErr(proto.WorkDirErrWriteFailed, fmt.Errorf("inspect %s: %w", identity.WorkDirMarkerFile, err))
	}
	if err := os.MkdirAll(effState, 0o700); err != nil {
		return proto.MachineWorkDirState{}, workDirRPCErr(proto.WorkDirErrWriteFailed, fmt.Errorf("prepare state dir: %w", err))
	}
	data, err := json.Marshal(workDirSettingPayload{Path: clean})
	if err != nil {
		return proto.MachineWorkDirState{}, workDirRPCErr(proto.WorkDirErrWriteFailed, err)
	}
	data = append(data, '\n')
	if err := writeAtomicFile0600(cfgPath, data); err != nil {
		return proto.MachineWorkDirState{}, workDirRPCErr(proto.WorkDirErrWriteFailed, fmt.Errorf("write %s: %w", identity.WorkDirSettingFile, err))
	}
	return r.getWorkDirLocked(home, stateDir), nil
}
