//go:build darwin

package node

// TestIMessagePackageAnswersLikeTheBuiltin is the Mac run (V2) harness for the #16271 iMessage provider hand-off
// (slice T16271-9). It starts the REAL official imessage package's darwin node program through this node's own plugin
// host — the same put/start path the manager uses, with extension.NodePackage repacking the registry tarball for this
// Mac's platform — and calls every reader case of the T16271-2 parity list through plugin.node.call {id: imessage}.
// It then stops the package with plugin.node.sync and calls the built-in reader (localConnector, which reaches the
// imessage module linked into this test binary) on the SAME synthetic home, comparing the decoded JSON of each pair
// and the code/message of each error pair.
//
// The test is opt-in and skips unless both variables are set:
//
//	PERSONA_IMESSAGE_PACKAGE  path to the official imessage package .tar.gz downloaded from the official registry
//	PERSONA_IMESSAGE_HOME     a copy of server/internal/modules/imessage/testdata/home (the synthetic Mac home)
//
// It needs no Xcode, hub or database; macOS ships /usr/bin/sqlite3, which the reader uses read-only. Cross-compile
// from Linux and run the binary on the Mac:
//
//	cd server
//	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go test -c -o /tmp/node-darwin-arm64.test ./internal/node
//	CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go test -c -o /tmp/node-darwin-amd64.test ./internal/node
//	# on the Mac (arm64):
//	PERSONA_IMESSAGE_PACKAGE=/path/to/imessage-<version>.tar.gz \
//	PERSONA_IMESSAGE_HOME=/path/to/the-home-copy \
//	  ./node-darwin-arm64.test -test.run TestIMessagePackageAnswersLikeTheBuiltin -test.v
//
// The optional real-home privacy verdict runs only when PERSONA_IMESSAGE_REAL_HOME_STATUS=1. It calls only
// connector.list on the user's real home and logs only the two status words (never a guide line, name or number).
// This harness never reads message content from a real home: every parity case runs against the synthetic fixture
// home, and the optional step is status-only.
//
// The binary must be the plain build: with -tags persona_without_imessage or persona_core_only the built-in reader is
// not linked and the test skips (there is then no built-in answer to compare).

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/imessagewire"
	_ "github.com/nwverse/persona/server/internal/modules/all/node" // wire the built-in imessage reader, as the node composition root does
	"github.com/nwverse/persona/server/internal/node/imessageport"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	imessagePackageEnv      = "PERSONA_IMESSAGE_PACKAGE"
	imessageHomeEnv         = "PERSONA_IMESSAGE_HOME"
	imessageRealStatusEnv   = "PERSONA_IMESSAGE_REAL_HOME_STATUS"
	imessageRealChildEnv    = "PERSONA_IMESSAGE_REAL_CHILD"
	imessageRealHomeEnv     = "PERSONA_IMESSAGE_REAL_HOME"
	imessageRealChildOutEnv = "PERSONA_IMESSAGE_REAL_CHILD_OUT"

	// imessageMissingChatID is the no_chat case of the T16271-2 reader list.
	imessageMissingChatID = "imessage-ffffffffffff"
)

// imessageParityQueries are the query strings used by the imessage module's search tests
// (changes_test.go TestSearch and TestSearchDoesNotMatchMaskedCodeDigits), run with the parity writer's
// {limit 20, days 36500, keep contacts} parameters. The last three exercise the multi-chat fixture's strings;
// against the standard synthetic home they simply answer empty on both sides.
var imessageParityQueries = []string{
	"周五",
	"验证码",
	"EXAMPLE.COM",
	"示例",
	" ",
	"123456",
	"1234",
	"654321",
	"482913",
	"verification code",
}

type imessageCase struct {
	name   string
	method string
	params json.RawMessage
}

type imessageCaseResult struct {
	raw json.RawMessage // the package's decoded answer payload
	err error           // the package's RPC error, if any
}

// imessageParity records the package phase's cases and answers so the built-in phase can replay the identical
// requests after the package is stopped.
type imessageParity struct {
	t       *testing.T
	n       *Node
	ph      *pluginHost
	prog    proto.PluginNodeProgram
	pkg     []byte
	start   proto.PluginNodeStart
	cases   []imessageCase
	results map[string]imessageCaseResult
}

// TestIMessagePackageAnswersLikeTheBuiltin runs the opt-in Mac parity harness described in the file comment.
func TestIMessagePackageAnswersLikeTheBuiltin(t *testing.T) {
	pkgPath := os.Getenv(imessagePackageEnv)
	home := os.Getenv(imessageHomeEnv)
	if pkgPath == "" || home == "" {
		t.Skipf("opt-in Mac parity harness: set %s to the official imessage package .tar.gz and %s to a copy of "+
			"server/internal/modules/imessage/testdata/home, cross-compile this package for darwin and run the test "+
			"binary on a Mac (see the comment at the top of this file)", imessagePackageEnv, imessageHomeEnv)
	}
	if imessageport.Serve(nodeModules()) == nil {
		t.Skip("the built-in imessage reader is not linked into this test binary (build without -tags " +
			"persona_without_imessage/persona_core_only, or with the imessage module switched off); there is no " +
			"built-in answer to compare the package against")
	}

	// Capture the real home before the test overrides HOME for the synthetic parity run; the optional real-home step
	// uses it.
	realHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("resolve the real home: %v", err)
	}
	// The synthetic home is fixed for the whole parity run. Set it before the built-in reader's once-per-process
	// home is computed and before any package process starts: HOME is in the plugin host's clean PassEnv, so the
	// package child reads the same synthetic home.
	t.Setenv("HOME", home)

	platform := runtime.GOOS + "-" + runtime.GOARCH // darwin-arm64 or darwin-amd64 on the Mac running this binary
	root := unpackIMessagePackage(t, pkgPath)
	manifest := loadIMessageManifest(t, root)
	if manifest.ID != imessagewire.ID {
		t.Fatalf("package manifest id %q, want %q", manifest.ID, imessagewire.ID)
	}
	if manifest.NodeProgram() == nil {
		t.Fatalf("package %s %s declares no node program", manifest.ID, manifest.Version)
	}
	command, ok := manifest.Node.Command.For(platform)
	if !ok {
		t.Fatalf("package %s %s has no node command for platform %s", manifest.ID, manifest.Version, platform)
	}

	// Repack the unpacked registry package into this platform's node package with the same function the manager's
	// node sync uses (extmgr.startExtensionNode → extension.NodePackageFile → extension.NodePackage).
	var pkgBuf bytes.Buffer
	if err := extension.NodePackage(manifest, root, platform, &pkgBuf); err != nil {
		t.Fatalf("build the %s node package: %v", platform, err)
	}
	pkgBytes := pkgBuf.Bytes()
	digest := sha256.Sum256(pkgBytes)
	prog := proto.PluginNodeProgram{
		ID:      imessagewire.ID,
		Version: manifest.Version,
		Digest:  hex.EncodeToString(digest[:]),
	}

	n, _ := pluginTestNode(t)
	ph := n.plugins()
	t.Cleanup(func() { ph.stop(imessagewire.ID) })
	if err := put(t, n, prog, pkgBytes); err != nil {
		t.Fatalf("install the package through plugin.node.put: %v", err)
	}

	// startParams is the shared test helper's start shape; adapt it to the real package: the hand-off id, the
	// manifest version, the platform command and the manifest's node args (["node"]). The test-plugin env and the
	// notes initialize payload are replaced by the package's own.
	start := startParams(manifest.Version, "")
	start.ID = imessagewire.ID
	start.Name = manifest.Name
	start.Command = command
	start.Args = manifest.Node.Args
	if len(start.Args) == 0 {
		start.Args = []string{"node"}
	}
	start.Env = manifest.Node.Env
	start.RPC = manifest.Node.SpeaksRPC()
	if keep := manifest.Node.KeepRunning; keep != "" {
		start.Keep = keep
	}
	initPayload, err := json.Marshal(extension.InitializeParams{
		Extension: extension.ExtensionInfo{ID: imessagewire.ID, Version: manifest.Version},
	})
	if err != nil {
		t.Fatal(err)
	}
	start.Init = proto.PluginNodeInitPayload(initPayload)

	startRes, err := pluginCall(t, n, "plugin.node.start", start)
	if err != nil {
		t.Fatalf("start the imessage package: %v", err)
	}
	state, ok := startRes.(proto.PluginNodeState)
	if !ok || state.State != "running" {
		t.Fatalf("imessage package start state: %+v (call error: %v)", startRes, err)
	}

	// The node appends PERSONA_NODE_PRIVACY_PROGRAM to the spawned program's environment (privacy_env.go); assert it
	// is present in the actual process spec the plugin host started.
	privacyProgram := imessageRunPrivacyProgram(t, ph)
	if privacyProgram == "" {
		t.Fatal("the started package's environment has no non-empty PERSONA_NODE_PRIVACY_PROGRAM")
	}
	t.Logf("the package process received PERSONA_NODE_PRIVACY_PROGRAM=%q", privacyProgram)

	h := &imessageParity{t: t, n: n, ph: ph, prog: prog, pkg: pkgBytes, start: start, results: map[string]imessageCaseResult{}}

	// Package phase: every reader case while the real package runs under id imessage. The T16271-2 list's
	// list_not_mac case is not exercised here: on a darwin node both the package and localConnector answer the Mac
	// list (the mac flag is runtime.GOOS == "darwin"), and the not-a-Mac empty list is covered by the imessage
	// module's own TestLocalConnectorsOnlyOnAMac.
	h.recordPackage("list", "connector.list", map[string]any{"id": imessagewire.ID})
	h.recordPackage("chats_all", "connector.chats", map[string]any{"id": imessagewire.ID, "limit": 50})
	var chatsAll struct {
		Chats []struct {
			ID string `json:"id"`
		} `json:"chats"`
	}
	if h.results["chats_all"].err != nil {
		t.Fatalf("package chats_all failed: %v", h.results["chats_all"].err)
	}
	if err := json.Unmarshal(h.results["chats_all"].raw, &chatsAll); err != nil {
		t.Fatalf("decode package chats_all %s: %v", h.results["chats_all"].raw, err)
	}
	var chatIDs []string
	for _, c := range chatsAll.Chats {
		chatIDs = append(chatIDs, c.ID)
	}
	if len(chatIDs) == 0 {
		t.Fatal("chats_all returned no conversations on the synthetic home")
	}

	h.recordPackage("chats_small", "connector.chats", map[string]any{"id": imessagewire.ID, "limit": 2})
	var chatsSmall struct {
		Before string `json:"before"`
	}
	if h.results["chats_small"].err == nil {
		_ = json.Unmarshal(h.results["chats_small"].raw, &chatsSmall)
	}
	h.recordPackage("chats_small_next", "connector.chats", map[string]any{
		"id": imessagewire.ID, "limit": 2, "before": chatsSmall.Before,
	})
	h.recordPackage("chats_contacts", "connector.chats", map[string]any{
		"id": imessagewire.ID, "limit": 50, "keep": "contacts",
	})

	// One older pair per conversation of chats_all: the app view (no keep) and the Persona view (keep=contacts).
	for _, id := range chatIDs {
		h.recordPackage("older_"+id, "connector.older", map[string]any{
			"id": imessagewire.ID, "chat": id, "limit": 200,
		})
		h.recordPackage("older_contacts_"+id, "connector.older", map[string]any{
			"id": imessagewire.ID, "chat": id, "limit": 200, "keep": "contacts",
		})
	}

	h.recordPackage("changes_first", "connector.changes", map[string]any{
		"id": imessagewire.ID, "cursor": "", "limit": 300, "days": 36500, "keep": "contacts",
	})
	h.recordPackage("changes_small", "connector.changes", map[string]any{
		"id": imessagewire.ID, "cursor": "", "limit": 3, "days": 36500, "keep": "contacts",
	})
	var changesSmall struct {
		Next string `json:"next"`
	}
	if h.results["changes_small"].err == nil {
		_ = json.Unmarshal(h.results["changes_small"].raw, &changesSmall)
	}
	h.recordPackage("changes_small_next", "connector.changes", map[string]any{
		"id": imessagewire.ID, "cursor": changesSmall.Next, "limit": 3, "days": 36500, "keep": "contacts",
	})

	for i, query := range imessageParityQueries {
		h.recordPackage(fmt.Sprintf("search_%02d", i), "connector.search", map[string]any{
			"id": imessagewire.ID, "query": query, "limit": 20, "days": 36500, "keep": "contacts",
		})
	}

	// The coded and plain error cases of the T16271-2 list.
	h.recordPackage("err_no_chat", "connector.older", map[string]any{
		"id": imessagewire.ID, "chat": imessageMissingChatID, "limit": 200,
	})
	h.recordPackage("err_unknown_method", "connector.nope", map[string]any{"id": imessagewire.ID})
	h.recordPackage("err_other_id", "connector.chats", map[string]any{"id": "other", "limit": 50})

	// Stop the package with the same empty sync the manager sends when the id is no longer installed; the hand-off
	// resolver now answers from the built-in reader in this process.
	if _, err := pluginCall(t, n, "plugin.node.sync", proto.PluginNodeSync{
		Programs:  []proto.PluginNodeProgram{},
		Installed: []string{},
	}); err != nil {
		t.Fatalf("plugin.node.sync without the package: %v", err)
	}

	// Built-in phase: replay the identical requests through localConnector on the same synthetic home and compare.
	for _, c := range h.cases {
		builtinRes, builtinErr := localConnector(context.Background(), c.method, c.params)
		h.compare(c.name, c.method, builtinRes, builtinErr)
	}

	// Optional, explicitly requested real-home privacy verdict: status-only, never content.
	if os.Getenv(imessageRealStatusEnv) == "1" {
		runIMessageRealHomeStatus(t, h, realHome, privacyProgram)
	}
}

// recordPackage runs one case against the running package and stores the answer and the exact request for replay.
func (h *imessageParity) recordPackage(name, method string, params any) {
	h.t.Helper()
	rawParams, err := json.Marshal(params)
	if err != nil {
		h.t.Fatalf("%s: marshal params: %v", name, err)
	}
	raw, callErr := handoffCall(h.t, h.n, method, json.RawMessage(rawParams))
	h.cases = append(h.cases, imessageCase{name: name, method: method, params: rawParams})
	h.results[name] = imessageCaseResult{raw: raw, err: callErr}
}

// compare pairs the package result with the built-in result: successes compare as decoded JSON values (key order and
// whitespace irrelevant); errors compare code and message.
func (h *imessageParity) compare(name, method string, builtin any, builtinErr error) {
	h.t.Helper()
	pkg := h.results[name]
	if (pkg.err == nil) != (builtinErr == nil) {
		h.t.Fatalf("%s (%s): error presence differs — package: %v; built-in: %v", name, method, pkg.err, builtinErr)
	}
	if pkg.err != nil {
		pkgCode, pkgMessage := imessageErrorCodeMessage(pkg.err)
		builtinCode, builtinMessage := imessageErrorCodeMessage(builtinErr)
		if pkgCode != builtinCode || pkgMessage != builtinMessage {
			h.t.Fatalf("%s (%s): error differs — package code=%q message=%q; built-in code=%q message=%q",
				name, method, pkgCode, pkgMessage, builtinCode, builtinMessage)
		}
		h.t.Logf("case %-28s error code=%q message=%q matches", name, pkgCode, pkgMessage)
		return
	}

	var pkgValue, builtinValue any
	if err := json.Unmarshal(pkg.raw, &pkgValue); err != nil {
		h.t.Fatalf("%s: decode package answer %s: %v", name, pkg.raw, err)
	}
	builtinJSON, err := json.Marshal(builtin)
	if err != nil {
		h.t.Fatalf("%s: marshal built-in answer: %v", name, err)
	}
	if err := json.Unmarshal(builtinJSON, &builtinValue); err != nil {
		h.t.Fatalf("%s: decode built-in answer %s: %v", name, builtinJSON, err)
	}
	if !reflect.DeepEqual(pkgValue, builtinValue) {
		h.t.Fatalf("%s (%s): answers differ\npackage:\n%s\nbuilt-in:\n%s",
			name, method, indentIMessageJSON(pkg.raw), indentIMessageJSON(builtinJSON))
	}
	h.t.Logf("case %-28s answers equal", name)
}

// imessageErrorCodeMessage normalizes an error from either side to its RPC code and message. The package's RPC errors
// decode as *rpc.Error; a plain reader error (for example the blank-query validation) round-trips with an empty code.
func imessageErrorCodeMessage(err error) (code, message string) {
	var rpcErr *rpc.Error
	if errors.As(err, &rpcErr) {
		return rpcErr.Code, rpcErr.Message
	}
	if err != nil {
		return "", err.Error()
	}
	return "", ""
}

func indentIMessageJSON(b []byte) string {
	var buf bytes.Buffer
	if err := json.Indent(&buf, b, "", "  "); err != nil {
		return string(b)
	}
	return buf.String()
}

// unpackIMessagePackage unpacks the downloaded registry tarball into a fresh temp directory and returns the directory
// that contains the manifest (the archive may have a single top-level directory).
func unpackIMessagePackage(t *testing.T, pkgPath string) string {
	t.Helper()
	fi, err := os.Stat(pkgPath)
	if err != nil || fi.IsDir() {
		t.Fatalf("%s %q is not a readable package file: %v", imessagePackageEnv, pkgPath, err)
	}
	dir := filepath.Join(t.TempDir(), "package")
	if err := extension.UnpackNodePackage(pkgPath, dir); err != nil {
		t.Fatalf("unpack the package %s: %v", pkgPath, err)
	}
	return imessageManifestRoot(t, dir)
}

func imessageManifestRoot(t *testing.T, dir string) string {
	t.Helper()
	if imessageHasManifest(dir) {
		return dir
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) == 1 && entries[0].IsDir() && imessageHasManifest(filepath.Join(dir, entries[0].Name())) {
		return filepath.Join(dir, entries[0].Name())
	}
	t.Fatalf("the package has no %s (or legacy %s) at its root or in its single top-level directory",
		extension.ManifestFile, extension.LegacyManifestFile)
	return ""
}

func imessageHasManifest(dir string) bool {
	for _, name := range []string{extension.ManifestFile, extension.LegacyManifestFile} {
		if fi, err := os.Stat(filepath.Join(dir, name)); err == nil && !fi.IsDir() {
			return true
		}
	}
	return false
}

func loadIMessageManifest(t *testing.T, root string) *extension.Manifest {
	t.Helper()
	data, err := os.ReadFile(extension.ManifestPath(root))
	if err != nil {
		data, err = os.ReadFile(filepath.Join(root, extension.LegacyManifestFile))
		if err != nil {
			t.Fatalf("read the package manifest in %s: %v", root, err)
		}
	}
	manifest, err := extension.Parse(data)
	if err != nil {
		t.Fatalf("parse and validate the package manifest: %v", err)
	}
	return manifest
}

// imessageRunPrivacyProgram returns the PERSONA_NODE_PRIVACY_PROGRAM entry of the running package process's actual
// host spec environment (the []string ph.run built and passed to host.Start).
func imessageRunPrivacyProgram(t *testing.T, ph *pluginHost) string {
	t.Helper()
	ph.mu.Lock()
	run := ph.running[imessagewire.ID]
	ph.mu.Unlock()
	if run == nil {
		t.Fatal("the plugin host has no running imessage package")
	}
	for _, kv := range run.proc.Spec().Env {
		key, value, ok := strings.Cut(kv, "=")
		if ok && key == "PERSONA_NODE_PRIVACY_PROGRAM" {
			return value
		}
	}
	return ""
}

// decodeIMessageList extracts the single connector row's status word and denial guide from a connector.list answer.
func decodeIMessageList(t *testing.T, raw json.RawMessage) (status string, guide []string) {
	t.Helper()
	var list struct {
		Connectors []struct {
			Status string   `json:"status"`
			Guide  []string `json:"guide"`
		} `json:"connectors"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatalf("decode connector.list %s: %v", raw, err)
	}
	if len(list.Connectors) != 1 {
		t.Fatalf("connector.list returned %d connector rows: %s", len(list.Connectors), raw)
	}
	return list.Connectors[0].Status, list.Connectors[0].Guide
}

// runIMessageRealHomeStatus is the optional, approval-gated step: compare the macOS privacy verdict (status word
// only) of the package and the built-in on the user's REAL home. The package is restarted with HOME pointed at the
// real home; the built-in verdict is taken in a re-executed child test process because the imessage reader binds its
// home once per process (the synthetic parity run already bound this process to the synthetic home).
func runIMessageRealHomeStatus(t *testing.T, h *imessageParity, realHome, privacyProgram string) {
	t.Helper()
	t.Setenv("HOME", realHome)

	h.ph.stop(imessagewire.ID)
	if err := put(t, h.n, h.prog, h.pkg); err != nil {
		t.Fatalf("real-home check: reinstall the package: %v", err)
	}
	if _, err := pluginCall(t, h.n, "plugin.node.start", h.start); err != nil {
		t.Fatalf("real-home check: start the package: %v", err)
	}
	// Only connector.list: no content method is called on the real home.
	raw, err := handoffCall(t, h.n, "connector.list", json.RawMessage(`{"id":"imessage"}`))
	if err != nil {
		t.Fatalf("real-home check: package connector.list: %v", err)
	}
	pkgStatus, pkgGuide := decodeIMessageList(t, raw)
	builtinStatus := imessageRealBuiltinStatusChild(t, realHome)

	// Log only the status words: never a guide line, a contact name, a number or a path from the real home.
	t.Logf("real-home connector.list status words: package=%s builtin=%s", pkgStatus, builtinStatus)
	if pkgStatus != builtinStatus {
		t.Fatalf("real-home privacy verdicts differ: package status %q, built-in status %q", pkgStatus, builtinStatus)
	}
	if pkgStatus == "no_permission" {
		program := imessageRunPrivacyProgram(t, h.ph)
		if program == "" {
			program = privacyProgram
		}
		if program == "" || !strings.Contains(strings.Join(pkgGuide, "\n"), program) {
			t.Fatal("the package's no_permission guide does not name the PERSONA_NODE_PRIVACY_PROGRAM value")
		}
		t.Log("real-home no_permission: the package guide names PERSONA_NODE_PRIVACY_PROGRAM (yes)")
	}
}

// imessageRealBuiltinStatusChild re-executes this test binary as TestIMessageRealHomeBuiltinChild with HOME set to the
// real home and returns the built-in reader's connector.list status word. The child writes its verdict to a file.
func imessageRealBuiltinStatusChild(t *testing.T, realHome string) string {
	t.Helper()
	outFile := filepath.Join(t.TempDir(), "real-builtin-status.json")
	self, err := os.Executable()
	if err != nil {
		t.Fatalf("locate the running test binary: %v", err)
	}
	cmd := exec.Command(self, "-test.run=^TestIMessageRealHomeBuiltinChild$", "-test.v=false")
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	cmd.Env = append(os.Environ(),
		imessageRealChildEnv+"=1",
		imessageRealHomeEnv+"="+realHome,
		imessageRealChildOutEnv+"="+outFile,
	)
	if err := cmd.Run(); err != nil {
		t.Fatalf("built-in real-home child failed: %v\n%s", err, output.String())
	}
	data, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatalf("read the built-in child verdict: %v", err)
	}
	var verdict struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(data, &verdict); err != nil {
		t.Fatalf("decode the built-in child verdict %q: %v", string(data), err)
	}
	return verdict.Status
}

// TestIMessageRealHomeBuiltinChild is the fresh-process half of the optional real-home check. It runs only when the
// parent re-executes the binary with PERSONA_IMESSAGE_REAL_CHILD=1; a normal test run skips it. It calls only
// connector.list through the built-in reader and writes the status word and guide to the file named by
// PERSONA_IMESSAGE_REAL_CHILD_OUT.
func TestIMessageRealHomeBuiltinChild(t *testing.T) {
	if os.Getenv(imessageRealChildEnv) != "1" {
		t.Skip("helper re-executed by TestIMessagePackageAnswersLikeTheBuiltin only")
	}
	realHome := os.Getenv(imessageRealHomeEnv)
	outFile := os.Getenv(imessageRealChildOutEnv)
	if realHome == "" || outFile == "" {
		t.Fatalf("the child needs %s and %s", imessageRealHomeEnv, imessageRealChildOutEnv)
	}
	t.Setenv("HOME", realHome)

	verdict := map[string]any{}
	res, err := localConnector(context.Background(), "connector.list", json.RawMessage(`{"id":"imessage"}`))
	if err != nil {
		code, message := imessageErrorCodeMessage(err)
		verdict = map[string]any{"status": "", "error_code": code, "error_message": message}
	} else {
		raw, marshalErr := json.Marshal(res)
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		status, guide := decodeIMessageList(t, raw)
		verdict = map[string]any{"status": status, "guide": guide}
	}
	data, err := json.Marshal(verdict)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outFile, data, 0o600); err != nil {
		t.Fatalf("write the child verdict: %v", err)
	}
}
