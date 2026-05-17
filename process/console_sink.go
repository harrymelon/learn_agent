package process

import (
	"fmt"
	"strings"
	"sync"
)

type ConsoleSink struct {
	mu sync.Mutex
}

func NewConsoleSink() *ConsoleSink {
	return &ConsoleSink{}
}

func (s *ConsoleSink) Emit(ev Event) error {
	if !consoleEventVisible(ev) {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	parts := []string{
		"[process]",
		ev.Name,
		ev.Phase,
	}
	if ev.DurationMS > 0 {
		parts = append(parts, fmt.Sprintf("%dms", ev.DurationMS))
	}
	if ev.Error != "" {
		parts = append(parts, "error="+ev.Error)
	}
	if msg := compactAttrs(ev.Attrs); msg != "" {
		parts = append(parts, msg)
	}
	fmt.Println(strings.Join(parts, " "))
	return nil
}

func consoleEventVisible(ev Event) bool {
	if ev.Kind == "run" {
		return true
	}
	if ev.Phase == "error" {
		return true
	}
	if ev.Kind == "workflow" && (ev.Phase == "start" || ev.Phase == "done") {
		return true
	}
	if ev.Name == "knowledge.split.pool" && (ev.Phase == "start" || ev.Phase == "done") {
		return true
	}
	if ev.Name == "knowledge.ingest.record" && ev.Phase == "done" {
		if done, ok := ev.Attrs["done"].(int); ok {
			return done%10 == 0
		}
	}
	return false
}

func compactAttrs(attrs map[string]any) string {
	if len(attrs) == 0 {
		return ""
	}
	keys := []string{"done", "total", "count", "questions", "path", "status"}
	var parts []string
	for _, key := range keys {
		if v, ok := attrs[key]; ok {
			parts = append(parts, fmt.Sprintf("%s=%v", key, v))
		}
	}
	return strings.Join(parts, " ")
}
