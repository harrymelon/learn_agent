package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
)

type FileSessionStore struct {
	Dir string
}

func (s FileSessionStore) Save(session *Session) (string, error) {
	dir := s.Dir
	if dir == "" {
		dir = "data"
	}

	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", err
	}

	path := filepath.Join(dir, "session-"+session.ID+".json")
	data, err := json.MarshalIndent(session, "", "  ")
	if err != nil {
		return "", err
	}

	if err := os.WriteFile(path, data, 0644); err != nil {
		return "", err
	}

	return path, nil
}
