package larkgate

import "sync"

// Always is the routes the user allowed for the rest of a conversation outside the assistant ("Always allow in this
// session"). It lives as long as one hub connection's node: the next connection asks again. The zero Always covers
// nothing.
type Always struct {
	mu     sync.Mutex
	routes map[sessionRoute]struct{}
}

// sessionRoute is a route (LarkPattern) in one conversation.
type sessionRoute struct{ session, route string }

// Covers says whether route needs no new confirmation in session.
func (a *Always) Covers(session, route string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, ok := a.routes[sessionRoute{session, route}]
	return ok
}

// Remember keeps the user's "always" for route in session.
func (a *Always) Remember(session, route string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.routes == nil {
		a.routes = map[sessionRoute]struct{}{}
	}
	a.routes[sessionRoute{session, route}] = struct{}{}
}

// Forget takes back everything the user allowed in session, and nothing of any other conversation.
func (a *Always) Forget(session string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for k := range a.routes {
		if k.session == session {
			delete(a.routes, k)
		}
	}
}
