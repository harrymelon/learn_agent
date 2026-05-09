package llm

import (
	"bufio"
	"errors"
	"io"
	"strings"
)

type sseEvent struct {
	Data string
}

func readSSE(reader io.Reader, handle func(sseEvent) error) (bool, error) {
	doneSeen := false
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	for scanner.Scan() {
		line := scanner.Text()
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}

		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			doneSeen = true
			break
		}
		if err := handle(sseEvent{Data: data}); err != nil {
			return doneSeen, err
		}
	}

	return doneSeen, scanner.Err()
}

func isUnexpectedEOF(err error) bool {
	return errors.Is(err, io.ErrUnexpectedEOF) ||
		strings.Contains(strings.ToLower(err.Error()), "unexpected eof")
}
