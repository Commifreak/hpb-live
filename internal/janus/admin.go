// Package janus implements a small client for the Janus Admin API over
// WebSockets and turns handle_info answers into per-connection statistics.
package janus

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/coder/websocket"
)

const adminSubprotocol = "janus-admin-protocol"

// ErrNotConnected is returned when no admin connection is available.
var ErrNotConnected = errors.New("janus admin api not connected")

// Admin is a persistent Janus Admin API connection. It is safe for
// concurrent use; requests are multiplexed by transaction id.
type Admin struct {
	url    string
	secret string

	mu      sync.Mutex
	conn    *websocket.Conn
	pending map[string]chan json.RawMessage
	closed  chan struct{}
}

// NewAdmin creates an Admin API client. It connects lazily.
func NewAdmin(url, secret string) *Admin {
	return &Admin{url: url, secret: secret}
}

func (a *Admin) connect(ctx context.Context) (*websocket.Conn, chan struct{}, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.conn != nil {
		return a.conn, a.closed, nil
	}
	dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, resp, err := websocket.Dial(dctx, a.url, &websocket.DialOptions{
		Subprotocols: []string{adminSubprotocol},
	})
	if resp != nil && resp.Body != nil {
		resp.Body.Close()
	}
	if err != nil {
		return nil, nil, fmt.Errorf("connect %s: %w (is admin_ws enabled in janus.transport.websockets.jcfg?)", a.url, err)
	}
	conn.SetReadLimit(64 << 20)
	a.conn = conn
	a.pending = map[string]chan json.RawMessage{}
	a.closed = make(chan struct{})
	go a.readLoop(conn, a.closed)
	return conn, a.closed, nil
}

func (a *Admin) readLoop(conn *websocket.Conn, closed chan struct{}) {
	defer func() {
		a.mu.Lock()
		if a.conn == conn {
			a.conn = nil
			for _, ch := range a.pending {
				close(ch)
			}
			a.pending = nil
		}
		a.mu.Unlock()
		close(closed)
		conn.CloseNow()
	}()
	for {
		_, data, err := conn.Read(context.Background())
		if err != nil {
			return
		}
		var head struct {
			Transaction string `json:"transaction"`
		}
		if json.Unmarshal(data, &head) != nil || head.Transaction == "" {
			continue
		}
		a.mu.Lock()
		ch, ok := a.pending[head.Transaction]
		if ok {
			delete(a.pending, head.Transaction)
		}
		a.mu.Unlock()
		if ok {
			ch <- data
		}
	}
}

// Close terminates the connection.
func (a *Admin) Close() {
	a.mu.Lock()
	conn := a.conn
	a.mu.Unlock()
	if conn != nil {
		conn.Close(websocket.StatusNormalClosure, "bye")
	}
}

func newTransaction() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// APIError is an error answer of Janus.
type APIError struct {
	Code   int    `json:"code"`
	Reason string `json:"reason"`
}

func (e *APIError) Error() string { return fmt.Sprintf("janus error %d: %s", e.Code, e.Reason) }

// Request sends an admin request and returns the raw answer.
func (a *Admin) Request(ctx context.Context, req map[string]any) (json.RawMessage, error) {
	conn, closed, err := a.connect(ctx)
	if err != nil {
		return nil, err
	}
	tx := newTransaction()
	msg := make(map[string]any, len(req)+2)
	for k, v := range req {
		msg[k] = v
	}
	msg["transaction"] = tx
	if a.secret != "" {
		msg["admin_secret"] = a.secret
	}
	data, err := json.Marshal(msg)
	if err != nil {
		return nil, err
	}
	ch := make(chan json.RawMessage, 1)
	a.mu.Lock()
	if a.pending == nil {
		a.mu.Unlock()
		return nil, ErrNotConnected
	}
	a.pending[tx] = ch
	a.mu.Unlock()

	cleanup := func() {
		a.mu.Lock()
		if a.pending != nil {
			delete(a.pending, tx)
		}
		a.mu.Unlock()
	}

	wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := conn.Write(wctx, websocket.MessageText, data); err != nil {
		cleanup()
		conn.CloseNow()
		return nil, fmt.Errorf("write: %w", err)
	}
	select {
	case resp, ok := <-ch:
		if !ok {
			return nil, ErrNotConnected
		}
		var head struct {
			Janus string    `json:"janus"`
			Error *APIError `json:"error"`
		}
		if err := json.Unmarshal(resp, &head); err != nil {
			return resp, err
		}
		if head.Janus == "error" && head.Error != nil {
			return resp, head.Error
		}
		return resp, nil
	case <-closed:
		return nil, ErrNotConnected
	case <-wctx.Done():
		cleanup()
		return nil, fmt.Errorf("timeout waiting for %v", req["janus"])
	}
}

// ServerInfo is a subset of the "info" answer.
type ServerInfo struct {
	Name             string `json:"name"`
	VersionString    string `json:"version_string"`
	Version          int    `json:"version"`
	LocalIP          string `json:"local-ip"`
	PublicIP         string `json:"public-ip"`
	IPv6             bool   `json:"ipv6"`
	ICETCP           bool   `json:"ice-tcp"`
	FullTrickle      bool   `json:"full-trickle"`
	StaticEventLoops int    `json:"static-event-loops"`
	Plugins          map[string]struct {
		Name          string `json:"name"`
		VersionString string `json:"version_string"`
	} `json:"plugins"`
	Transports map[string]struct {
		Name string `json:"name"`
	} `json:"transports"`
	Events map[string]struct {
		Name string `json:"name"`
	} `json:"events"`
}

// Info returns server information.
func (a *Admin) Info(ctx context.Context) (*ServerInfo, json.RawMessage, error) {
	raw, err := a.Request(ctx, map[string]any{"janus": "info"})
	if err != nil {
		return nil, raw, err
	}
	var info ServerInfo
	if err := json.Unmarshal(raw, &info); err != nil {
		return nil, raw, err
	}
	return &info, raw, nil
}

// ListSessions returns all session ids.
func (a *Admin) ListSessions(ctx context.Context) ([]uint64, error) {
	raw, err := a.Request(ctx, map[string]any{"janus": "list_sessions"})
	if err != nil {
		return nil, err
	}
	var r struct {
		Sessions []uint64 `json:"sessions"`
	}
	return r.Sessions, json.Unmarshal(raw, &r)
}

// ListHandles returns all handle ids of a session.
func (a *Admin) ListHandles(ctx context.Context, session uint64) ([]uint64, error) {
	raw, err := a.Request(ctx, map[string]any{"janus": "list_handles", "session_id": session})
	if err != nil {
		return nil, err
	}
	var r struct {
		Handles []uint64 `json:"handles"`
	}
	return r.Handles, json.Unmarshal(raw, &r)
}

// HandleInfo returns the raw "info" object of a handle.
func (a *Admin) HandleInfo(ctx context.Context, session, handle uint64) (json.RawMessage, error) {
	raw, err := a.Request(ctx, map[string]any{"janus": "handle_info", "session_id": session, "handle_id": handle})
	if err != nil {
		return nil, err
	}
	var r struct {
		Info json.RawMessage `json:"info"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, err
	}
	return r.Info, nil
}

// VideoRoom is one entry of the videoroom "list" answer.
type VideoRoom struct {
	Room            uint64 `json:"room"`
	Description     string `json:"description"`
	NumParticipants int    `json:"num_participants"`
	Bitrate         int64  `json:"bitrate"`
	AudioCodec      string `json:"audiocodec"`
	VideoCodec      string `json:"videocodec"`
}

// ListVideoRooms asks the videoroom plugin for its rooms.
func (a *Admin) ListVideoRooms(ctx context.Context) ([]VideoRoom, json.RawMessage, error) {
	raw, err := a.Request(ctx, map[string]any{
		"janus":   "message_plugin",
		"plugin":  "janus.plugin.videoroom",
		"request": map[string]any{"request": "list"},
	})
	if err != nil {
		return nil, raw, err
	}
	var r struct {
		Response struct {
			VideoRoom string      `json:"videoroom"`
			List      []VideoRoom `json:"list"`
			ErrorCode int         `json:"error_code"`
			Error     string      `json:"error"`
		} `json:"response"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, raw, err
	}
	if r.Response.Error != "" {
		return nil, raw, fmt.Errorf("videoroom list: %s", r.Response.Error)
	}
	return r.Response.List, raw, nil
}
