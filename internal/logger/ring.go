package logger

import (
	"regexp"
	"strings"
	"sync"
)

var ansiRe = regexp.MustCompile(`\x1b\[[0-9;]*m`)

// Ring is an io.Writer that keeps the last max log lines in memory, so the bot can show them in Slack.
// shortcut: only covers logs since the process started, read journalctl for older ones.
type Ring struct {
	mu    sync.Mutex
	lines []string
	max   int
}

// NewRing creates a Ring holding up to max lines.
func NewRing(max int) *Ring {
	return &Ring{max: max}
}

func (r *Ring) Write(p []byte) (int, error) {
	text := ansiRe.ReplaceAllString(string(p), "")
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		r.lines = append(r.lines, line)
	}
	if over := len(r.lines) - r.max; over > 0 {
		r.lines = append([]string(nil), r.lines[over:]...)
	}
	return len(p), nil
}

// Last returns up to n of the most recent lines, oldest first.
func (r *Ring) Last(n int) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if n > len(r.lines) {
		n = len(r.lines)
	}
	return append([]string(nil), r.lines[len(r.lines)-n:]...)
}
