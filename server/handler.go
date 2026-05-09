package server

import (
	"encoding/json"
	"errors"
	"fmt"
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
			"GET /jobs/{job_id}",
			"GET /jobs/{job_id}/events",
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

func (s *Server) handleJobs(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/jobs/")
	path = strings.Trim(path, "/")
	if path == "" {
		writeError(w, http.StatusBadRequest, "job_id_required")
		return
	}

	if strings.HasSuffix(path, "/events") {
		jobID := strings.TrimSuffix(path, "/events")
		jobID = strings.Trim(jobID, "/")
		s.handleJobEvents(w, r, jobID)
		return
	}

	s.handleGetJob(w, r, path)
}

func (s *Server) handleGetJob(w http.ResponseWriter, r *http.Request, jobID string) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	job, ok := s.service.Jobs().Get(jobID)
	if !ok {
		writeError(w, http.StatusNotFound, "job_not_found")
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (s *Server) handleJobEvents(w http.ResponseWriter, r *http.Request, jobID string) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	if _, ok := s.service.Jobs().Get(jobID); !ok {
		writeError(w, http.StatusNotFound, "job_not_found")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming_not_supported")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	events, cancel := s.service.Jobs().Subscribe(jobID)
	defer cancel()

	fmt.Fprint(w, ": connected\n\n")
	flusher.Flush()

	for {
		select {
		case <-r.Context().Done():
			return
		case event, ok := <-events:
			if !ok {
				return
			}
			data, _ := json.Marshal(event)
			fmt.Fprintf(w, "event: %s\n", event.Type)
			fmt.Fprintf(w, "data: %s\n\n", data)
			flusher.Flush()
		}
	}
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
