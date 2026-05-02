package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"learn_agent/service"
)

type chatRequest struct {
	SessionID string `json:"session_id"`
	Prompt    string `json:"prompt"`
}

type closeSessionRequest struct {
	SessionID string `json:"session_id"`
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{
		"status": "ok",
	})
}

func (s *Server) handleHelp(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"routes": []string{
			"GET /health",
			"GET /help",
			"POST /session/new",
			"POST /session/close",
			"POST /chat",
		},
	})
}

func (s *Server) handleNewSession(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.service.NewSession())
}

func (s *Server) handleCloseSession(w http.ResponseWriter, r *http.Request) {
	var request closeSessionRequest
	if err := decodeJSON(r, &request); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json")
		return
	}

	request.SessionID = strings.TrimSpace(request.SessionID)
	if request.SessionID == "" {
		writeError(w, http.StatusBadRequest, "session_id_required")
		return
	}

	result, err := s.service.CloseSession(request.SessionID)
	if err != nil {
		writeServiceError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleChat(w http.ResponseWriter, r *http.Request) {
	var request chatRequest
	if err := decodeJSON(r, &request); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json")
		return
	}

	request.Prompt = strings.TrimSpace(request.Prompt)
	if request.Prompt == "" {
		writeError(w, http.StatusBadRequest, "prompt_required")
		return
	}

	result, err := s.service.RunTurn(r.Context(), request.SessionID, request.Prompt)
	if err != nil {
		writeServiceError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, result)
}

func decodeJSON(r *http.Request, target any) error {
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	return decoder.Decode(target)
}

func writeServiceError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, service.ErrEmptyPrompt):
		writeError(w, http.StatusBadRequest, "prompt_required")
	case errors.Is(err, service.ErrSessionBusy):
		writeError(w, http.StatusConflict, "session_busy")
	case errors.Is(err, service.ErrSessionNotFound):
		writeError(w, http.StatusNotFound, "session_not_found")
	default:
		writeError(w, http.StatusInternalServerError, err.Error())
	}
}
