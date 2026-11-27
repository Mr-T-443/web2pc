package webui

import (
	"encoding/json"
	"net/http"
	"strings"

	"web2pc/internal/config"
	"web2pc/internal/execx"
	"web2pc/internal/telemetry"
)

func (s *Server) handleUpsertSSHProfile(w http.ResponseWriter, r *http.Request) {
	var body config.SSHProfileUpdate
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	if err := s.store.UpsertSSHProfile(body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	s.exec.EvictSSHProfile(body.Name)
	s.hub.Log(telemetry.LevelInfo, "SSH", "Saved profile %q (%s:%d)", body.Name, body.Host, max(22, body.Port))
	writeJSON(w, http.StatusOK, map[string]any{"settings": s.store.Redacted()})
}

func (s *Server) handleDeleteSSHProfile(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := s.store.DeleteSSHProfile(name); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	s.exec.EvictSSHProfile(name)
	s.hub.Log(telemetry.LevelInfo, "SSH", "Deleted profile %q", name)
	writeJSON(w, http.StatusOK, map[string]any{"settings": s.store.Redacted()})
}

func (s *Server) handleTestSSHProfile(w http.ResponseWriter, r *http.Request) {
	var p execx.ExecParams
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	res := s.exec.TestSSH(r.Context(), p)
	code := http.StatusOK
	if !res.OK {
		s.hub.Log(telemetry.LevelWarn, "SSH", "Test failed target=%s err=%s", res.Target, res.Error)
	} else {
		s.hub.Log(telemetry.LevelInfo, "SSH", "Test OK target=%s (%dms, fp=%s)", res.Target, res.DialMs, res.Fingerprint)
	}
	writeJSON(w, code, res)
}

func (s *Server) handleTrustSSHHost(w http.ResponseWriter, r *http.Request) {
	var p execx.ExecParams
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	res, err := s.exec.TrustHostKey(r.Context(), p)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "result": res})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleSetInstructions(w http.ResponseWriter, r *http.Request) {
	var body struct {
		File string `json:"file"`
		Text string `json:"text"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	if err := s.store.SetSystemInstructions(body.File, body.Text); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	combined, fileErr := s.store.ResolveSystemInstructions()
	s.hub.Log(telemetry.LevelInfo, "SYS", "System instructions updated (file=%q, chars=%d)",
		strings.TrimSpace(body.File), len(combined))
	writeJSON(w, http.StatusOK, map[string]any{
		"settings":           s.store.Redacted(),
		"instructions_chars": len(combined),
		"instructions_err":   fileErr,
	})
}

func (s *Server) handleStartSession(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Target  string `json:"target"` // local | ssh
		Profile string `json:"profile"`
		Cols    int    `json:"cols"`
		Rows    int    `json:"rows"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	snap, err := s.exec.StartWebSession(r.Context(), body.Target, body.Profile, s.store.Get().ProjectRoot, body.Cols, body.Rows)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"session": snap})
}
