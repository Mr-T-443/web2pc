package webui

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

type wsControlMsg struct {
	Type string `json:"type"`
	Data string `json:"data"`
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
}

func (s *Server) newTerminalUpgrader() websocket.Upgrader {
	return websocket.Upgrader{
		ReadBufferSize:  4096,
		WriteBufferSize: 16384,
		CheckOrigin: func(r *http.Request) bool {
			orig := r.Header.Get("Origin")
			if orig == "" {
				return s.isLocalAdmin(r)
			}
			u, err := url.Parse(orig)
			if err != nil {
				return false
			}
			if s.lan {
				return s.isLANHost(u.Host)
			}
			return s.isLoopbackHost(u.Host)
		},
	}
}

func (s *Server) handleTerminalWS(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "session id is required"})
		return
	}
	replay, ch, unsub, _, err := s.exec.SubscribeSession(id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	defer unsub()

	upgrader := s.newTerminalUpgrader()
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()

	done := make(chan struct{})
	go s.pumpTerminalOutput(conn, replay, ch, done)
	s.readTerminalInput(conn, id, done)
}

func (s *Server) pumpTerminalOutput(conn *websocket.Conn, replay []byte, ch <-chan []byte, done <-chan struct{}) {
	if len(replay) > 0 {
		_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if err := conn.WriteMessage(websocket.BinaryMessage, replay); err != nil {
			return
		}
	}
	ping := time.NewTicker(25 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-done:
			return
		case <-ping.C:
			_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if err := conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		case chunk, ok := <-ch:
			if !ok {
				return
			}
			_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if err := conn.WriteMessage(websocket.BinaryMessage, chunk); err != nil {
				return
			}
		}
	}
}

func (s *Server) readTerminalInput(conn *websocket.Conn, id string, done chan struct{}) {
	defer close(done)
	for {
		mt, raw, err := conn.ReadMessage()
		if err != nil {
			return
		}
		if mt != websocket.TextMessage && mt != websocket.BinaryMessage {
			continue
		}
		s.dispatchWSFrame(id, raw)
	}
}

func (s *Server) dispatchWSFrame(id string, raw []byte) {
	var msg wsControlMsg
	if json.Unmarshal(raw, &msg) == nil && msg.Type != "" {
		switch msg.Type {
		case "input":
			_ = s.exec.WriteInput(id, msg.Data)
		case "resize":
			_ = s.exec.Resize(id, msg.Cols, msg.Rows)
		}
		return
	}
	_ = s.exec.WriteInput(id, string(raw))
}
