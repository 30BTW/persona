package record

// GuestRoomClaims is the in-flight deterministic room id map (session id -> room id), kept in memory only until the
// start reply is verified and the room is promoted. The store owns locking; the book itself has no mutex.
type GuestRoomClaims struct {
	claims map[string]string
}

// Reserve records id -> roomID. An empty id or room is ignored.
func (c *GuestRoomClaims) Reserve(id, roomID string) {
	if c == nil || id == "" || roomID == "" {
		return
	}
	if c.claims == nil {
		c.claims = map[string]string{}
	}
	c.claims[id] = roomID
}

// Discard drops the claim for id regardless of revocation.
func (c *GuestRoomClaims) Discard(id string) {
	if c != nil {
		delete(c.claims, id)
	}
}

// Get returns the provisional room id for id.
func (c *GuestRoomClaims) Get(id string) string {
	if c == nil {
		return ""
	}
	return c.claims[id]
}

// Take returns and removes the provisional room id for id.
func (c *GuestRoomClaims) Take(id string) string {
	if c == nil {
		return ""
	}
	roomID := c.claims[id]
	delete(c.claims, id)
	return roomID
}

// FindRoom returns the session id claiming roomID, if any.
func (c *GuestRoomClaims) FindRoom(roomID string) (string, bool) {
	if c == nil {
		return "", false
	}
	for id, rid := range c.claims {
		if rid == roomID {
			return id, true
		}
	}
	return "", false
}
