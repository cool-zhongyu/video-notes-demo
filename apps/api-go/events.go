package main

import "sync"

// noteHub fans out live summary fragments to SSE subscribers. Slow clients are
// allowed to drop fragments; the final note is always delivered via the task.
type noteHub struct {
	mu   sync.Mutex
	subs map[string]map[chan string]struct{}
}

func newNoteHub() *noteHub {
	return &noteHub{subs: make(map[string]map[chan string]struct{})}
}

func (h *noteHub) subscribe(taskID string) (<-chan string, func()) {
	channel := make(chan string, 64)
	h.mu.Lock()
	if h.subs[taskID] == nil {
		h.subs[taskID] = make(map[chan string]struct{})
	}
	h.subs[taskID][channel] = struct{}{}
	h.mu.Unlock()
	cancel := func() {
		h.mu.Lock()
		if group := h.subs[taskID]; group != nil {
			delete(group, channel)
			if len(group) == 0 {
				delete(h.subs, taskID)
			}
		}
		h.mu.Unlock()
	}
	return channel, cancel
}

func (h *noteHub) publish(taskID, text string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for channel := range h.subs[taskID] {
		select {
		case channel <- text:
		default:
		}
	}
}
