package server

import "net/http"

func (s *Server) Router() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /health", s.handleHealth)
	mux.HandleFunc("GET /help", s.handleHelp)
	mux.HandleFunc("POST /session/new", s.handleNewSession)
	mux.HandleFunc("POST /session/close", s.handleCloseSession)
	mux.HandleFunc("POST /chat", s.handleChat)
	mux.HandleFunc("GET /jobs/", s.handleJobs)

	return mux
}
