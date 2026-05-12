package knowledge

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// State 只维护一份持久化数据：已处理的 content_id 集合（断点续跑）。
//
// taxonomy 不再单独维护 —— 直接靠扫 tree/ 文件系统得出当前所有 path。
// pool 大小也是从文件系统读 questions.jsonl 行数得出。
// 这样磁盘永远是 single source of truth，无 state drift。
type State struct {
	mu        sync.Mutex
	stateDir  string
	processed map[string]struct{}
}

func NewState(stateDir string) (*State, error) {
	s := &State{
		stateDir:  stateDir,
		processed: map[string]struct{}{},
	}
	if err := s.loadProcessed(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *State) IsProcessed(contentID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.processed[contentID]
	return ok
}

func (s *State) MarkProcessed(contentID string) {
	s.mu.Lock()
	s.processed[contentID] = struct{}{}
	s.mu.Unlock()
}

func (s *State) Flush() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	ids := make([]string, 0, len(s.processed))
	for id := range s.processed {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	blob, _ := json.MarshalIndent(map[string]any{
		"ids":        ids,
		"updated_at": time.Now().UTC().Format(time.RFC3339),
	}, "", "  ")
	return writeAtomic(filepath.Join(s.stateDir, "processed_ids.json"), blob)
}

func (s *State) loadProcessed() error {
	path := filepath.Join(s.stateDir, "processed_ids.json")
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var blob struct {
		IDs []string `json:"ids"`
	}
	if err := json.Unmarshal(data, &blob); err != nil {
		return fmt.Errorf("processed_ids.json 解析失败: %w", err)
	}
	for _, id := range blob.IDs {
		s.processed[id] = struct{}{}
	}
	return nil
}

func writeAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
