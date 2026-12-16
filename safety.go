package main

// The safety rules. The owner picks a mode; no tool can change it. The
// rule lives here, in the server, so it holds no matter what the agent
// was told.
//
//	readonly  nothing on the console can be changed (the default)
//	full      everything the console lets a remote change
//
// In full mode the care is the agent's and the operator's: the playbook
// says what not to do with people in the room.

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

type Mode string

const (
	ModeReadOnly Mode = "readonly"
	ModeFull     Mode = "full"
)

func parseMode(s string) (Mode, error) {
	switch Mode(strings.ToLower(strings.TrimSpace(s))) {
	case ModeReadOnly, "read-only", "":
		return ModeReadOnly, nil
	case ModeFull:
		return ModeFull, nil
	}
	return "", fmt.Errorf("mode %q: use readonly or full", s)
}

// refusal explains, in words an operator can act on, why a change is not allowed.
type refusal string

func (r refusal) Error() string { return string(r) }

// checkChange applies the mode's rule to one change.
func checkChange(mode Mode, path string) error {
	if mode != ModeFull {
		return refusal("jamix is in read-only mode, so nothing on the console can be changed (" + path + "). The owner can allow changes by running: jamix mode full")
	}
	return nil
}

// changeLog is the record of every change jamix made or tried to make.
type changeLog struct {
	mu   sync.Mutex
	file string
}

type logEntry struct {
	Time   string `json:"time"`
	Path   string `json:"path"`
	Before string `json:"before"`
	Asked  string `json:"asked"`
	After  string `json:"after"`
	OK     bool   `json:"ok"`
	Reason string `json:"reason,omitempty"`
	Error  string `json:"error,omitempty"`
}

func (l *changeLog) add(e logEntry) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e.Time = time.Now().Format("2006-01-02 15:04:05")
	b, _ := json.Marshal(e)
	f, err := os.OpenFile(l.file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	f.Write(append(b, '\n'))
}

func (l *changeLog) tail(n int) []logEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	b, err := os.ReadFile(l.file)
	if err != nil {
		return nil
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	out := make([]logEntry, 0, len(lines))
	for _, ln := range lines {
		var e logEntry
		if json.Unmarshal([]byte(ln), &e) == nil {
			out = append(out, e)
		}
	}
	return out
}
