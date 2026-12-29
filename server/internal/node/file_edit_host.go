package node

import (
	filelocal "github.com/nwverse/persona/server/internal/node/machineops/local"
)

// fileEditor lazily builds the file edit owner. Production construction runs
// initFileEngines; white-box tests may build a Node with only home and logger.
func (n *Node) fileEditor() *filelocal.Editor {
	n.machineEditorOnce.Do(func() {
		if n.machineEditor == nil {
			n.machineEditor = filelocal.NewEditor(filesHost{n: n}, filesHost{n: n})
		}
	})
	return n.machineEditor
}

// initFileEngines runs while the Node is built, so concurrent requests only
// read the owner fields.
func (n *Node) initFileEngines() {
	editor := n.fileEditor()
	n.machineMaker = filelocal.NewMaker(filesHost{n: n}, filesHost{n: n}, editor)
}
