package server

import "learn_agent/service"

type Server struct {
	service *service.AgentService
}

func NewServer(service *service.AgentService) *Server {
	return &Server{service: service}
}
