package websocket

import (
	"context"
	"log/slog"
	"net/http"
	"sync"

	ws "github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/labstack/echo/v5"
)

// HubOption configures a Hub.
type HubOption func(*Hub)

// WithSessionIDFunc sets the function used to derive a session ID from the
// HTTP request. The default generates a random UUID.
func WithSessionIDFunc(fn func(r *http.Request) string) HubOption {
	return func(h *Hub) { h.sessionIDFunc = fn }
}

// WithSubjectIDFunc sets the function used to derive a subject (user) ID from
// the HTTP request. When nil (the default), no subject tracking occurs.
func WithSubjectIDFunc(fn func(r *http.Request) string) HubOption {
	return func(h *Hub) { h.subjectIDFunc = fn }
}

// WithOnMessage registers a callback invoked for every inbound client message.
// When nil (the default), the hub operates in server-push-only mode.
func WithOnMessage(fn func(*Client, []byte)) HubOption {
	return func(h *Hub) { h.onMessage = fn }
}

// WithAcceptOptions sets the websocket.AcceptOptions used when upgrading.
func WithAcceptOptions(opts *ws.AcceptOptions) HubOption {
	return func(h *Hub) { h.acceptOpts = opts }
}

// WithLogger sets the logger for the hub. Defaults to slog.Default().
func WithLogger(l *slog.Logger) HubOption {
	return func(h *Hub) { h.logger = l }
}

// WithSendBufferSize sets the per-client send channel buffer size.
// Default: 256. Values <= 0 are treated as the default.
func WithSendBufferSize(n int) HubOption {
	return func(h *Hub) { h.sendBufferSize = n }
}

// Hub manages WebSocket clients with session, subject, and room routing.
// It uses a pure mutex design with no background event-loop goroutine.
type Hub struct {
	mu       sync.RWMutex
	clients  map[string]*Client          // sessionID → client (1:1)
	subjects map[string]map[*Client]bool // subjectID → clients (1:many)
	rooms    map[string]map[*Client]bool // room → clients (many:many)

	sessionIDFunc  func(r *http.Request) string
	subjectIDFunc  func(r *http.Request) string
	onMessage      func(*Client, []byte)
	acceptOpts     *ws.AcceptOptions
	logger         *slog.Logger
	sendBufferSize int

	ctx       context.Context
	cancel    context.CancelFunc
	wg        sync.WaitGroup
	closeOnce sync.Once
	closed    bool // guarded by mu; once true, Handler rejects new connections
}

// NewHub creates a Hub with the given options.
func NewHub(opts ...HubOption) *Hub {
	ctx, cancel := context.WithCancel(context.Background())
	h := &Hub{
		clients:  make(map[string]*Client),
		subjects: make(map[string]map[*Client]bool),
		rooms:    make(map[string]map[*Client]bool),
		ctx:      ctx,
		cancel:   cancel,
	}
	for _, o := range opts {
		o(h)
	}
	if h.sessionIDFunc == nil {
		h.sessionIDFunc = func(_ *http.Request) string { return uuid.NewString() }
	}
	if h.logger == nil {
		h.logger = slog.Default()
	}
	if h.sendBufferSize <= 0 {
		h.sendBufferSize = sendBufferSize
	}
	return h
}

// Handler returns an Echo handler that upgrades HTTP connections to WebSocket.
func (h *Hub) Handler() echo.HandlerFunc {
	return func(c *echo.Context) error {
		conn, err := ws.Accept(c.Response(), c.Request(), h.acceptOpts)
		if err != nil {
			return err
		}

		sessionID := h.sessionIDFunc(c.Request())
		var subjectID string
		if h.subjectIDFunc != nil {
			subjectID = h.subjectIDFunc(c.Request())
		}

		client := &Client{
			SessionID: sessionID,
			SubjectID: subjectID,
			Rooms:     make(map[string]bool),
			Meta:      make(map[string]any),
			hub:       h,
			conn:      conn,
			send:      make(chan []byte, h.sendBufferSize),
		}

		// Register and increment the wait group under a single lock, gated on
		// the closed flag. This makes "is the hub still open?" and "account for
		// this pump" atomic with Close()'s "set closed, then Wait" — without it
		// wg.Add(1) could race wg.Wait() (a WaitGroup contract violation) and a
		// late connection could repopulate the maps Close just cleared.
		h.mu.Lock()
		if h.closed {
			h.mu.Unlock()
			_ = conn.Close(ws.StatusGoingAway, "hub closing")
			return nil
		}
		h.registerLocked(client)
		h.wg.Add(1)
		h.mu.Unlock()

		go func() {
			defer h.wg.Done()
			client.writePump(h.ctx)
		}()

		client.readPump(h.ctx, h.onMessage)
		return nil
	}
}

// Close cancels the hub context, waits for all pumps to exit, and clears maps.
// Safe to call multiple times.
func (h *Hub) Close() {
	h.closeOnce.Do(func() {
		// Mark closed first so any in-flight Handler either already incremented
		// wg under the lock (and is awaited below) or sees closed and bails out
		// without touching wg — so wg.Add never races the Wait.
		h.mu.Lock()
		h.closed = true
		h.mu.Unlock()

		h.cancel()
		h.wg.Wait()

		h.mu.Lock()
		clear(h.clients)
		clear(h.subjects)
		clear(h.rooms)
		h.mu.Unlock()
	})
}

// --- Sending ---

// SendToSession sends a message to the client with the given session ID.
// Returns true if the message was sent, false if the session was not found
// or the message was dropped.
func (h *Hub) SendToSession(sessionID string, msg []byte) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()

	if c, ok := h.clients[sessionID]; ok {
		return h.safeSend(c, msg)
	}
	return false
}

// SendToSubject sends a message to all clients associated with a subject ID.
// Returns the number of dropped messages.
func (h *Hub) SendToSubject(subjectID string, msg []byte) int {
	if subjectID == "" {
		return 0
	}

	h.mu.RLock()
	defer h.mu.RUnlock()

	dropped := 0
	for c := range h.subjects[subjectID] {
		if !h.safeSend(c, msg) {
			dropped++
		}
	}
	return dropped
}

// SendToRoom sends a message to all clients in a room.
// Returns the number of dropped messages.
func (h *Hub) SendToRoom(room string, msg []byte) int {
	h.mu.RLock()
	defer h.mu.RUnlock()

	dropped := 0
	for c := range h.rooms[room] {
		if !h.safeSend(c, msg) {
			dropped++
		}
	}
	return dropped
}

// SendToRoomExcept sends a message to all clients in a room except one session.
// Returns the number of dropped messages.
func (h *Hub) SendToRoomExcept(room string, msg []byte, exceptSessionID string) int {
	h.mu.RLock()
	defer h.mu.RUnlock()

	dropped := 0
	for c := range h.rooms[room] {
		if c.SessionID == exceptSessionID {
			continue
		}
		if !h.safeSend(c, msg) {
			dropped++
		}
	}
	return dropped
}

// Broadcast sends a message to every connected client.
// Returns the number of dropped messages.
func (h *Hub) Broadcast(msg []byte) int {
	h.mu.RLock()
	defer h.mu.RUnlock()

	dropped := 0
	for _, c := range h.clients {
		if !h.safeSend(c, msg) {
			dropped++
		}
	}
	return dropped
}

// --- Room management ---

// JoinRoom adds a client to a room. No-op if the client is no longer the
// registered client for its session (e.g. it disconnected, or was replaced by a
// reconnect): adding a stale client whose send channel is already closed would
// make the next SendToRoom/Broadcast panic on send-to-closed-channel.
func (h *Hub) JoinRoom(c *Client, room string) {
	h.mu.Lock()
	defer h.mu.Unlock()

	if h.clients[c.SessionID] != c {
		return
	}

	if h.rooms[room] == nil {
		h.rooms[room] = make(map[*Client]bool)
	}
	h.rooms[room][c] = true
	c.Rooms[room] = true
}

// LeaveRoom removes a client from a room.
func (h *Hub) LeaveRoom(c *Client, room string) {
	h.mu.Lock()
	defer h.mu.Unlock()

	if members, ok := h.rooms[room]; ok {
		delete(members, c)
		if len(members) == 0 {
			delete(h.rooms, room)
		}
	}
	delete(c.Rooms, room)
}

// --- Runtime subject association ---

// AssociateSubject associates a session with a subject ID at runtime (e.g.
// after authentication completes post-connection).
func (h *Hub) AssociateSubject(sessionID, subjectID string) {
	h.mu.Lock()
	defer h.mu.Unlock()

	c, ok := h.clients[sessionID]
	if !ok {
		return
	}

	// Remove from old subject group if present.
	if c.SubjectID != "" {
		if set, exists := h.subjects[c.SubjectID]; exists {
			delete(set, c)
			if len(set) == 0 {
				delete(h.subjects, c.SubjectID)
			}
		}
	}

	c.SubjectID = subjectID
	if subjectID != "" {
		if h.subjects[subjectID] == nil {
			h.subjects[subjectID] = make(map[*Client]bool)
		}
		h.subjects[subjectID][c] = true
	}
}

// --- Observability ---

// HubStats contains hub connection counts.
type HubStats struct {
	Clients  int
	Subjects int
	Rooms    int
}

// Stats returns current hub connection counts.
func (h *Hub) Stats() HubStats {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return HubStats{
		Clients:  len(h.clients),
		Subjects: len(h.subjects),
		Rooms:    len(h.rooms),
	}
}

// --- internal helpers ---

// registerLocked inserts a client into the hub maps. The caller must hold h.mu.
func (h *Hub) registerLocked(c *Client) {
	// If a client already exists for this session, clean it up first to
	// avoid orphaned goroutines and stale map entries.
	if old, ok := h.clients[c.SessionID]; ok {
		if old.SubjectID != "" {
			if set, exists := h.subjects[old.SubjectID]; exists {
				delete(set, old)
				if len(set) == 0 {
					delete(h.subjects, old.SubjectID)
				}
			}
		}
		for room := range old.Rooms {
			if members, exists := h.rooms[room]; exists {
				delete(members, old)
				if len(members) == 0 {
					delete(h.rooms, room)
				}
			}
		}
		close(old.send)
	}

	h.clients[c.SessionID] = c
	if c.SubjectID != "" {
		if h.subjects[c.SubjectID] == nil {
			h.subjects[c.SubjectID] = make(map[*Client]bool)
		}
		h.subjects[c.SubjectID][c] = true
	}
}

func (h *Hub) unregister(c *Client) {
	h.mu.Lock()
	defer h.mu.Unlock()

	// Only clean up if the client in the map is the same pointer.
	// A newer client may have already replaced this one via register.
	if existing := h.clients[c.SessionID]; existing != c {
		return
	}

	delete(h.clients, c.SessionID)

	if c.SubjectID != "" {
		if set, ok := h.subjects[c.SubjectID]; ok {
			delete(set, c)
			if len(set) == 0 {
				delete(h.subjects, c.SubjectID)
			}
		}
	}

	for room := range c.Rooms {
		if members, ok := h.rooms[room]; ok {
			delete(members, c)
			if len(members) == 0 {
				delete(h.rooms, room)
			}
		}
	}

	close(c.send)
}

// safeSend performs a non-blocking send to the client's send channel.
// Returns true if the message was sent, false if it was dropped.
func (h *Hub) safeSend(c *Client, msg []byte) bool {
	select {
	case c.send <- msg:
		return true
	default:
		h.logger.Warn("websocket: send buffer full, dropping message",
			"session_id", c.SessionID,
		)
		return false
	}
}
