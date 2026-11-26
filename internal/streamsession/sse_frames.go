package streamsession

import (
	"bytes"
	"strings"
)

type sseFrame struct {
	Event string
	Data  string
}

func splitSSEFrames(data []byte) []sseFrame {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		return nil
	}
	if !strings.Contains(trimmed, "\n") && !strings.HasPrefix(trimmed, "data:") && !strings.HasPrefix(trimmed, "event:") {
		return []sseFrame{{Data: trimmed}}
	}

	var frames []sseFrame
	blocks := bytes.Split([]byte(trimmed), []byte("\n\n"))
	for _, block := range blocks {
		var eventName string
		var lines []string
		for _, rawLine := range bytes.Split(block, []byte("\n")) {
			line := strings.TrimSpace(string(rawLine))
			switch {
			case strings.HasPrefix(line, "event:"):
				eventName = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			case strings.HasPrefix(line, "data:"):
				lines = append(lines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
			}
		}
		if len(lines) > 0 {
			frames = append(frames, sseFrame{Event: eventName, Data: strings.Join(lines, "\n")})
		}
	}
	return frames
}

func splitSSEDataPayloads(data []byte) []string {
	frames := splitSSEFrames(data)
	if len(frames) == 0 {
		return nil
	}
	out := make([]string, 0, len(frames))
	for _, frame := range frames {
		if frame.Data != "" {
			out = append(out, frame.Data)
		}
	}
	return out
}
