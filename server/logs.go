package server

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	serverLogMaxBytes = 20 << 20
	serverLogBackups  = 2
	serverLogMaxLine  = 4096
)

type serverLogRecord struct {
	Timestamp string `json:"timestamp"`
	Source    string `json:"source"`
	Level     string `json:"level"`
	Component string `json:"component,omitempty"`
	Message   string `json:"message"`
	SessionID string `json:"session_id,omitempty"`
	RunID     string `json:"run_id,omitempty"`
	Turn      int    `json:"turn,omitempty"`
}

type rotatingJSONLog struct {
	mu   sync.Mutex
	path string
	file *os.File
	size int64
}

var (
	serverLogMu        sync.Mutex
	serverLogSink      *rotatingJSONLog
	serverLogRef       *log.Logger
	serverDebugEnabled atomic.Bool
	secretPattern      = regexp.MustCompile(`(?i)(api[_-]?key|access[_-]?token|refresh[_-]?token|password|secret|authorization)(\s*[=:]\s*|\s+)(bearer\s+)?([^\s,;]+)|\bsk-[A-Za-z0-9_-]{12,}`)
)

func init() {
	serverDebugEnabled.Store(os.Getenv("ADMAGENT_DEBUG_LOGGING") == "1")
}

// ServerLogPath 返回源码 Agent server 的 JSONL 日志路径。
func ServerLogPath() string {
	if dir := os.Getenv("ADMAGENT_LOG_DIR"); dir != "" && filepath.IsAbs(dir) {
		return filepath.Join(dir, "adm-server.jsonl")
	}
	if local := os.Getenv("LOCALAPPDATA"); local != "" {
		return filepath.Join(local, "ADMX", "adm-server.jsonl")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "share", "admx", "adm-server.jsonl")
}

func ServerLogPaths() []string {
	path := ServerLogPath()
	return []string{path + ".2", path + ".1", path}
}

// DesktopLogPaths 返回桌面端 JSONL 日志路径，按最旧代到当前代排列。
func DesktopLogPaths() []string {
	path := os.Getenv("ADMAGENT_DESKTOP_LOG")
	if path == "" {
		return nil
	}
	return []string{path + ".2", path + ".1", path}
}

func openRotatingJSONLog(path string) (*rotatingJSONLog, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	return &rotatingJSONLog{path: path, file: file, size: info.Size()}, nil
}

func (w *rotatingJSONLog) rotateLocked(next int64) error {
	if w.size+next <= serverLogMaxBytes {
		return nil
	}
	if w.file != nil {
		_ = w.file.Close()
		w.file = nil
	}
	_ = os.Remove(w.path + ".2")
	if _, err := os.Stat(w.path + ".1"); err == nil {
		if err := os.Rename(w.path+".1", w.path+".2"); err != nil {
			return err
		}
	}
	if _, err := os.Stat(w.path); err == nil {
		if err := os.Rename(w.path, w.path+".1"); err != nil {
			return err
		}
	}
	file, err := os.OpenFile(w.path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	w.file = file
	w.size = 0
	return nil
}

func (w *rotatingJSONLog) writeRecordLocked(record serverLogRecord) (int, error) {
	data, err := json.Marshal(record)
	if err != nil {
		return 0, err
	}
	if !serverDebugEnabled.Load() && record.Level != "WARN" && record.Level != "ERROR" {
		return len(data), nil
	}
	data = append(data, '\n')
	if err := w.rotateLocked(int64(len(data))); err != nil {
		return 0, err
	}
	if w.file == nil {
		file, openErr := os.OpenFile(w.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if openErr != nil {
			return 0, openErr
		}
		w.file = file
	}
	n, err := w.file.Write(data)
	w.size += int64(n)
	return n, err
}

func (w *rotatingJSONLog) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	line := strings.TrimSpace(string(p))
	if line == "" {
		return len(p), nil
	}
	if _, err := w.writeRecordLocked(parseServerLogLine(line)); err != nil {
		return 0, err
	}
	return len(p), nil
}

func parseServerLogLine(line string) serverLogRecord {
	level := "INFO"
	lower := strings.ToLower(line)
	if strings.HasPrefix(lower, "error ") || strings.HasPrefix(lower, "panic:") || strings.Contains(lower, " ! ") {
		level = "ERROR"
	} else if strings.HasPrefix(lower, "warn ") || strings.Contains(lower, " warn ") || strings.Contains(lower, "timeout") {
		level = "WARN"
	}
	component := "server"
	message := line
	if i := strings.Index(line, ": "); i > 0 && i < 48 {
		candidate := strings.Trim(line[:i], " []")
		if candidate != "" && !strings.Contains(candidate, " ") {
			component = candidate
			message = line[i+2:]
		}
	}
	message = secretPattern.ReplaceAllStringFunc(message, func(match string) string {
		if strings.HasPrefix(strings.ToLower(match), "sk-") {
			return "[REDACTED]"
		}
		if at := strings.IndexAny(match, "=: "); at >= 0 {
			return match[:at+1] + "[REDACTED]"
		}
		return "[REDACTED]"
	})
	if len(message) > serverLogMaxLine {
		message = message[:serverLogMaxLine] + "…[truncated]"
	}
	record := serverLogRecord{Timestamp: time.Now().UTC().Format(time.RFC3339Nano), Source: "server", Level: level, Component: component, Message: message}
	for _, token := range strings.Fields(line) {
		parts := strings.SplitN(token, "=", 2)
		if len(parts) != 2 {
			continue
		}
		switch parts[0] {
		case "session", "session_id":
			record.SessionID = strings.Trim(parts[1], "\"',")
		case "run", "run_id":
			record.RunID = strings.Trim(parts[1], "\"',")
		case "step", "turn":
			fmt.Sscanf(parts[1], "%d", &record.Turn)
		}
	}
	return record
}

func slog() *log.Logger {
	serverLogMu.Lock()
	defer serverLogMu.Unlock()
	if serverLogRef == nil {
		sink, err := openRotatingJSONLog(ServerLogPath())
		if err != nil {
			serverLogRef = log.New(io.Discard, "", 0)
			return serverLogRef
		}
		serverLogSink = sink
		serverLogRef = log.New(sink, "", 0)
	}
	return serverLogRef
}

func clearServerLogs() error {
	serverLogMu.Lock()
	sink := serverLogSink
	serverLogMu.Unlock()
	if sink == nil {
		for _, path := range ServerLogPaths() {
			_ = os.Remove(path)
		}
		return nil
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if sink.file != nil {
		_ = sink.file.Close()
	}
	for _, path := range ServerLogPaths()[:2] {
		_ = os.Remove(path)
	}
	file, err := os.OpenFile(sink.path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		sink.file = nil
		sink.size = 0
		return err
	}
	sink.file = file
	sink.size = 0
	return nil
}

func readServerLogRecords(paths []string, max int, source, level, sessionID string, turn int) ([]serverLogRecord, error) {
	if max < 1 {
		max = 200
	}
	if max > 1000 {
		max = 1000
	}
	ring := make([]serverLogRecord, max)
	n, next := 0, 0
	for _, path := range paths {
		file, err := os.Open(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		scanner := bufio.NewScanner(file)
		scanner.Buffer(make([]byte, 4096), 1<<20)
		for scanner.Scan() {
			var record serverLogRecord
			if json.Unmarshal(scanner.Bytes(), &record) != nil {
				continue
			}
			if (source != "" && !strings.EqualFold(record.Source, source)) || (level != "" && !strings.EqualFold(record.Level, level)) || (sessionID != "" && record.SessionID != sessionID) || (turn > 0 && record.Turn != turn) {
				continue
			}
			ring[next] = record
			next = (next + 1) % max
			if n < max {
				n++
			}
		}
		scanErr := scanner.Err()
		_ = file.Close()
		if scanErr != nil {
			return nil, scanErr
		}
	}
	out := make([]serverLogRecord, 0, n)
	start := (next - n + max) % max
	for i := 0; i < n; i++ {
		out = append(out, ring[(start+i)%max])
	}
	return out, nil
}
