// Wave 12-2 guest prepare core: validates the hub's guest/meeting prepare
// payload, creates the directory and writes only the room/guest instructions.
// The node root keeps the Node methods and builds the JSON reply map.
package assistant

import (
	"cmp"
	"encoding/json"
	"errors"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/node/nodekit"
	execassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
)

// W122GuestPrepareReply is the portable prepare response the root turns into the
// hub JSON object.
type W122GuestPrepareReply struct {
	cwd      string
	kind     string
	meeting  bool
	startIDs bool
	maxTools int
	webRead  bool
}

// NewW122GuestPrepareReply builds a prepare projection.
func NewW122GuestPrepareReply(cwd, kind string, meeting bool, maxTools int) W122GuestPrepareReply {
	return W122GuestPrepareReply{cwd: cwd, kind: kind, meeting: meeting, startIDs: meeting, maxTools: maxTools, webRead: meeting}
}

func (r W122GuestPrepareReply) Cwd() string    { return r.cwd }
func (r W122GuestPrepareReply) Kind() string   { return r.kind }
func (r W122GuestPrepareReply) Meeting() bool  { return r.meeting }
func (r W122GuestPrepareReply) StartIDs() bool { return r.startIDs }
func (r W122GuestPrepareReply) MaxTools() int  { return r.maxTools }
func (r W122GuestPrepareReply) WebRead() bool  { return r.webRead }

// W122GuestPrepareDeps lists the node directory checks prepare needs.
type W122GuestPrepareDeps interface {
	PreparedDir(rel string) (string, error)
	OwnerPath(cwd string) bool
}

// W122GuestPrepare creates a guest directory and writes its instructions.
func W122GuestPrepare(d W122GuestPrepareDeps, params json.RawMessage) (W122GuestPrepareReply, error) {
	relDir, claudeMD, kind, err := nodekit.ParseGuestPrepare(params, execassistant.GuestMeeting, W122GuestMeetingRoomDir)
	if err != nil || filepath.IsAbs(relDir) {
		return W122GuestPrepareReply{}, cmp.Or(err, errors.New("bad guest dir"))
	}
	dir, err := d.PreparedDir(relDir)
	if err != nil {
		return W122GuestPrepareReply{}, err
	}
	if d.OwnerPath(dir) {
		return W122GuestPrepareReply{}, errors.New("bad guest dir")
	}
	if err := nodekit.WriteGuestInstructions(dir, claudeMD); err != nil {
		return W122GuestPrepareReply{}, err
	}
	return NewW122GuestPrepareReply(dir, kind, kind == execassistant.GuestMeeting, execassistant.GuestMaxMeetingTools), nil
}
