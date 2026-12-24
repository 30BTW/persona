package supervisequeue

import "sync"

// HeldBack is the to-dos whose signal a pass of the supervision watch worked out and did not raise. The zero HeldBack is
// ready to use.
type HeldBack struct {
	mu    sync.Mutex
	todos map[string]bool
}

// Add holds to-do id back.
func (h *HeldBack) Add(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.todos == nil {
		h.todos = map[string]bool{}
	}
	h.todos[id] = true
}

// Take is the to-dos held back since the last Take, the caller's own and never nil.
func (h *HeldBack) Take() map[string]bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	todos := h.todos
	if h.todos = nil; todos == nil {
		todos = map[string]bool{}
	}
	return todos
}
