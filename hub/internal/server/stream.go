package server

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"gemini-usage-hub/internal/model"
)

type streamSubscriber struct {
	nodeID string
	ch     chan model.RemoteCommand
}

type commandBroker struct {
	mu   sync.RWMutex
	subs map[string]map[*streamSubscriber]struct{}
}

func newCommandBroker() *commandBroker {
	return &commandBroker{
		subs: make(map[string]map[*streamSubscriber]struct{}),
	}
}

func (b *commandBroker) subscribe(nodeID string) *streamSubscriber {
	sub := &streamSubscriber{
		nodeID: nodeID,
		ch:     make(chan model.RemoteCommand, 8),
	}
	b.mu.Lock()
	if b.subs[nodeID] == nil {
		b.subs[nodeID] = make(map[*streamSubscriber]struct{})
	}
	b.subs[nodeID][sub] = struct{}{}
	b.mu.Unlock()
	return sub
}

func (b *commandBroker) unsubscribe(sub *streamSubscriber) {
	b.mu.Lock()
	if set, ok := b.subs[sub.nodeID]; ok {
		delete(set, sub)
		if len(set) == 0 {
			delete(b.subs, sub.nodeID)
		}
	}
	b.mu.Unlock()
}

// broadcast delivers cmd to all matching connected SSE collectors in <5ms.
// Returns the number of distinct node IDs woken immediately.
func (b *commandBroker) broadcast(cmd model.RemoteCommand) int {
	b.mu.RLock()
	defer b.mu.RUnlock()

	wokenNodes := 0
	for nodeID, set := range b.subs {
		if cmd.TargetNodeID != "all" && cmd.TargetNodeID != nodeID {
			continue
		}
		nodeWoken := false
		for sub := range set {
			select {
			case sub.ch <- cmd:
				nodeWoken = true
			default:
			}
		}
		if nodeWoken {
			wokenNodes++
		}
	}
	return wokenNodes
}

func (b *commandBroker) connectedNodes() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return len(b.subs)
}

// BroadcastCommand pushes a newly enqueued command to all live SSE collectors.
func (s *Server) BroadcastCommand(cmd model.RemoteCommand) int {
	if s.broker == nil {
		return 0
	}
	pushed := s.broker.broadcast(cmd)
	if pushed > 0 {
		log.Printf("[hub] sse broadcast: cmd=%s -> woke %d live collector(s)", cmd.ID, pushed)
	}
	return pushed
}

// handleEventStream serves a lightweight localhost-friendly SSE push channel
// (GET /api/events/stream) so Chrome MV3 extensions wake up immediately (<50ms)
// on QQ "刷新" or Web UI triggers without 1-minute polling latency.
func (s *Server) handleEventStream(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	q := r.URL.Query()
	nodeID := strings.TrimSpace(q.Get("nodeId"))
	if nodeID == "" {
		writeJSON(w, r, http.StatusBadRequest, map[string]any{"ok": false, "error": "nodeId is required"})
		return
	}
	label := strings.TrimSpace(q.Get("label"))
	collectorType := strings.TrimSpace(q.Get("collectorType"))
	email := strings.TrimSpace(q.Get("email"))

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	sub := s.broker.subscribe(nodeID)
	defer func() {
		s.broker.unsubscribe(sub)
		log.Printf("[hub] sse disconnected: node=%s (live=%d)", nodeID, s.broker.connectedNodes())
	}()

	// Register node online immediately and check if an unexpired command is already waiting.
	pendingCmd := s.Store.PollCommand(nodeID, label, collectorType, email, s.Now())
	log.Printf("[hub] sse connected: node=%s label=%q (live=%d)", nodeID, label, s.broker.connectedNodes())

	helloJSON, _ := json.Marshal(map[string]any{"nodeId": nodeID, "ok": true})
	_, _ = fmt.Fprintf(w, "event: connected\ndata: %s\n\n", helloJSON)
	if pendingCmd != nil {
		if cmdJSON, err := json.Marshal(pendingCmd); err == nil {
			log.Printf("[hub] sse instant dispatch pending: node=%s -> cmd=%s", nodeID, pendingCmd.ID)
			_, _ = fmt.Fprintf(w, "event: command\ndata: %s\n\n", cmdJSON)
		}
	}
	flusher.Flush()

	pingInterval := s.SSEPingInterval
	if pingInterval <= 0 {
		pingInterval = 20 * time.Second
	}
	ticker := time.NewTicker(pingInterval)
	defer ticker.Stop()

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case cmd := <-sub.ch:
			cmdJSON, err := json.Marshal(cmd)
			if err != nil {
				continue
			}
			if _, err := fmt.Fprintf(w, "event: command\ndata: %s\n\n", cmdJSON); err != nil {
				return
			}
			flusher.Flush()
		case <-ticker.C:
			s.Store.TouchNode(nodeID, label, collectorType, email, s.Now())
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}
