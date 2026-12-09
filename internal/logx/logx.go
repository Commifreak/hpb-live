// Package logx provides a small logger that writes to stdout and keeps the
// most recent lines in memory for the debug bundle.
package logx

import (
	"fmt"
	"os"
	"sync"
	"time"
)

// Level of a log line.
type Level int

const (
	LevelDebug Level = iota
	LevelInfo
	LevelWarn
	LevelError
)

func (l Level) String() string {
	switch l {
	case LevelDebug:
		return "DEBUG"
	case LevelInfo:
		return "INFO"
	case LevelWarn:
		return "WARN"
	default:
		return "ERROR"
	}
}

const ringSize = 500

var (
	mu       sync.Mutex
	minLevel = LevelInfo
	ring     = make([]string, 0, ringSize)
)

// SetDebug enables or disables debug output.
func SetDebug(on bool) {
	mu.Lock()
	defer mu.Unlock()
	if on {
		minLevel = LevelDebug
	} else {
		minLevel = LevelInfo
	}
}

// DebugEnabled reports whether debug output is enabled.
func DebugEnabled() bool {
	mu.Lock()
	defer mu.Unlock()
	return minLevel == LevelDebug
}

func logf(l Level, format string, args ...any) {
	mu.Lock()
	defer mu.Unlock()
	if l < minLevel {
		return
	}
	line := fmt.Sprintf("%s %-5s %s", time.Now().UTC().Format(time.RFC3339), l, fmt.Sprintf(format, args...))
	fmt.Fprintln(os.Stdout, line)
	if len(ring) >= ringSize {
		copy(ring, ring[1:])
		ring = ring[:ringSize-1]
	}
	ring = append(ring, line)
}

// Debugf logs at debug level. Callers must redact sensitive data themselves.
func Debugf(format string, args ...any) { logf(LevelDebug, format, args...) }

// Infof logs at info level.
func Infof(format string, args ...any) { logf(LevelInfo, format, args...) }

// Warnf logs at warn level.
func Warnf(format string, args ...any) { logf(LevelWarn, format, args...) }

// Errorf logs at error level.
func Errorf(format string, args ...any) { logf(LevelError, format, args...) }

// Recent returns a copy of the most recent log lines.
func Recent() []string {
	mu.Lock()
	defer mu.Unlock()
	out := make([]string, len(ring))
	copy(out, ring)
	return out
}
