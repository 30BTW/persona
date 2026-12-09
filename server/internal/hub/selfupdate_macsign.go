package hub

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/nodesign"
	"github.com/nwverse/persona/server/internal/nodeupdate"
	"github.com/nwverse/persona/server/internal/update"
)

const macReleaseCodesignTimeout = 30 * time.Second

type releaseDarwinSigner interface {
	Sign(ctx context.Context, path string) error
}

var (
	macReleaseSignHost = func() bool { return runtime.GOOS == "darwin" }
	macReleaseGoArch   = func() string { return runtime.GOARCH }

	releaseOfficialSigned = nodeupdate.OfficialSigned
	releaseCheckBinary    = update.CheckBinary
	newReleaseSigner      = func(cfg nodesign.Config, program string) releaseDarwinSigner {
		return nodesign.New(cfg, program)
	}
	releaseCodesignRun = func(ctx context.Context, args ...string) ([]byte, error) {
		cctx, cancel := context.WithTimeout(ctx, macReleaseCodesignTimeout)
		defer cancel()
		cmd := exec.CommandContext(cctx, "/usr/bin/codesign", args...)
		cmd.WaitDelay = time.Second
		out, err := cmd.CombinedOutput()
		if cctx.Err() != nil && errors.Is(cctx.Err(), context.DeadlineExceeded) {
			err = fmt.Errorf("codesign timed out after %s: %w", macReleaseCodesignTimeout, context.DeadlineExceeded)
		}
		return out, err
	}

	releaseDesignatedRe = lazyre.New(`(?m)^(?:# )?designated => (.+)$`)
	releaseIdentifierRe = lazyre.New(`(?m)^Identifier=(.+)$`)
	releaseAnchorCertRe = lazyre.New(`\b(?:anchor|certificate)\b`)
	releaseCDHashRe     = lazyre.New(`\bcdhash\b`)
)

type installedCodeSignature struct {
	identifier  string
	requirement string
}

func (u *updater) nodeSigningConfigPath() string {
	if u != nil && u.h != nil && u.h.cfg != nil && u.h.cfg.dir != "" {
		return filepath.Join(u.h.cfg.dir, nodesign.File)
	}
	return nodesign.Path()
}

func inspectInstalledSignature(ctx context.Context, path string) (installedCodeSignature, error) {
	if path == "" {
		return installedCodeSignature{}, nil
	}
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return installedCodeSignature{}, nil
		}
		return installedCodeSignature{}, err
	}
	out, err := releaseCodesignRun(ctx, "-d", "-r-", "--verbose=2", path)
	text := string(out)
	if err != nil {
		if strings.Contains(text, "not signed at all") {
			return installedCodeSignature{}, nil
		}
		return installedCodeSignature{}, fmt.Errorf("inspect signature of %s: %s (%w)", path, strings.Join(strings.Fields(text), " "), err)
	}
	m := releaseDesignatedRe.FindStringSubmatch(text)
	if m == nil {
		return installedCodeSignature{}, nil
	}
	req := strings.TrimSpace(m[1])
	if req == "" || strings.Contains(text, "Signature=adhoc") || releaseCDHashRe.MatchString(req) || !releaseAnchorCertRe.MatchString(req) {
		return installedCodeSignature{}, nil
	}
	sig := installedCodeSignature{requirement: req}
	if idMatch := releaseIdentifierRe.FindStringSubmatch(text); idMatch != nil {
		sig.identifier = strings.TrimSpace(idMatch[1])
	}
	return sig, nil
}

func verifyRequirement(ctx context.Context, path, requirement string) error {
	out, err := releaseCodesignRun(ctx, "--verify", "--strict", "-R", "="+requirement, path)
	if err != nil {
		detail := strings.Join(strings.Fields(string(out)), " ")
		if detail != "" {
			return fmt.Errorf("signed binary %s does not satisfy installed requirement: %s (%w)", filepath.Base(path), detail, err)
		}
		return fmt.Errorf("signed binary %s does not satisfy installed requirement: %w", filepath.Base(path), err)
	}
	return nil
}

func parseDarwinPackageName(name string) (program, arch string, ok bool) {
	for _, a := range []string{"arm64", "amd64"} {
		suffix := "-darwin-" + a
		if prog, found := strings.CutSuffix(name, suffix); found {
			switch prog {
			case "personad", "persona-node", "persona-manager", "persona-link":
				return prog, a, true
			}
		}
	}
	return "", "", false
}

// signReleaseDarwin keeps macOS TCC grants intact across release-channel Hub
// self-updates when an official release ships ad-hoc Darwin binaries. Already
// verified certificate-backed release signatures are left untouched. When a
// certificate-signed installation receives an ad-hoc release with no local
// node-signing.json configured, the update stops before swapping live files.
func (u *updater) signReleaseDarwin(ctx context.Context, target, bin string, programs map[string]string, nodes string, m *update.Manifest) error {
	if !macReleaseSignHost() {
		return nil
	}
	cfg, err := nodesign.Load(u.nodeSigningConfigPath())
	if err != nil {
		return err
	}
	hubSig, err := inspectInstalledSignature(ctx, target)
	if err != nil {
		return err
	}
	binDir := filepath.Dir(target)
	signOne := func(stagedPath, installedPath, program string, recheck bool) (bool, error) {
		if stagedPath == "" || releaseOfficialSigned(ctx, stagedPath) {
			return false, nil
		}
		var sig installedCodeSignature
		if installedPath == target {
			sig = hubSig
		} else {
			sig, err = inspectInstalledSignature(ctx, installedPath)
			if err != nil {
				return false, err
			}
		}
		if cfg.Identity == "" {
			if sig.requirement != "" || hubSig.requirement != "" {
				return false, fmt.Errorf("%s: release binary is ad-hoc signed while the installed Mac program is certificate-signed; configure %s or install a signed release", program, nodesign.File)
			}
			return false, nil
		}
		progCfg := cfg
		if program != "personad" && program != "persona-node" {
			progCfg.Identifier = ""
		}
		if sig.requirement != "" && sig.identifier != "" {
			progCfg.Identifier = sig.identifier
		}
		signer := newReleaseSigner(progCfg, program)
		if signer == nil {
			return false, fmt.Errorf("%s: local Mac signer unavailable for %s", program, nodesign.File)
		}
		if err := signer.Sign(ctx, stagedPath); err != nil {
			return false, fmt.Errorf("%s: %w", program, err)
		}
		if sig.requirement != "" {
			if err := verifyRequirement(ctx, stagedPath, sig.requirement); err != nil {
				return false, fmt.Errorf("%s: %w", program, err)
			}
		}
		if recheck {
			if err := releaseCheckBinary(ctx, stagedPath, m); err != nil {
				return false, fmt.Errorf("%s: signed binary check failed: %w", program, err)
			}
		}
		return true, nil
	}

	signedBin, err := signOne(bin, target, "personad", true)
	if err != nil {
		return err
	}
	signedPrograms := map[string]bool{}
	for _, name := range update.ProgramNames {
		pb := programs[name]
		if pb == "" {
			continue
		}
		didSign, err := signOne(pb, filepath.Join(binDir, name), name, true)
		if err != nil {
			return err
		}
		signedPrograms[name] = didSign
	}
	if nodes == "" {
		return nil
	}
	ownPlat := "darwin-" + macReleaseGoArch()
	// Mirror newly signed native Hub/manager binaries into staged nodes/ so published
	// packages keep identical bytes and SHA-256 digests without signing twice.
	if signedBin {
		dst := filepath.Join(nodes, update.PackageName("personad", ownPlat))
		if info, statErr := os.Lstat(dst); statErr == nil && info.Mode().IsRegular() {
			if err := update.InstallPrepared(dst, bin); err != nil {
				return err
			}
		}
	}
	if signedPrograms["persona-manager"] && programs["persona-manager"] != "" {
		dst := filepath.Join(nodes, update.PackageName("persona-manager", ownPlat))
		if info, statErr := os.Lstat(dst); statErr == nil && info.Mode().IsRegular() {
			if err := update.InstallPrepared(dst, programs["persona-manager"]); err != nil {
				return err
			}
		}
	}

	entries, err := os.ReadDir(nodes)
	if err != nil {
		return err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	nodeDir := identity.NodeBinaryDir()
	for _, entry := range entries {
		name := entry.Name()
		program, arch, ok := parseDarwinPackageName(name)
		if !ok {
			continue
		}
		stagedPkg := filepath.Join(nodes, name)
		info, statErr := os.Lstat(stagedPkg)
		if statErr != nil || !info.Mode().IsRegular() {
			continue
		}
		if arch == macReleaseGoArch() && ((program == "personad" && signedBin) || (program == "persona-manager" && signedPrograms["persona-manager"])) {
			continue
		}
		installedPkg := filepath.Join(binDir, program)
		if program == "personad" {
			installedPkg = target
		} else if _, stErr := os.Stat(installedPkg); stErr != nil {
			pkgCopy := filepath.Join(nodeDir, name)
			if _, pkErr := os.Stat(pkgCopy); pkErr == nil {
				installedPkg = pkgCopy
			}
		}
		recheck := program == "persona-node" && arch == macReleaseGoArch()
		if _, err := signOne(stagedPkg, installedPkg, program, recheck); err != nil {
			return err
		}
	}
	return nil
}
