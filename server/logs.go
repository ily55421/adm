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
const (
	serverLogDebug = iota
	serverLogInfo
	serverLogWarn
	serverLogError
)

type serverLogRecord struct {
	Boot        string         `json:"boot,omitempty"`
	Component   string         `json:"comp,omitempty"`
	Event       string         `json:"evt,omitempty"`
	Level       string         `json:"lvl,omitempty"`
	Message     string         `json:"msg,omitempty"`
	Origin      string         `json:"origin,omitempty"`
	PID         int            `json:"pid,omitempty"`
	Process     string         `json:"proc,omitempty"`
	Sequence    uint64         `json:"seq,omitempty"`
	Source      string         `json:"src,omitempty"`
	Timestamp   string         `json:"ts,omitempty"`
	TimestampMS int64          `json:"ts_ms,omitempty"`
	Schema      int            `json:"schema,omitempty"`
	Version     int            `json:"v,omitempty"`
	Trace       map[string]any `json:"trace,omitempty"`
	Fields      map[string]any `json:"-"`
	SessionID   string         `json:"-"`
	RunID       string         `json:"-"`
	Turn        int            `json:"-"`
}

type rotatingJSONLog struct {
	mu   sync.Mutex
	path string
	file *os.File
	size int64
}

var (
	serverLogBootID    = randUUID()
	serverLogSequence  atomic.Uint64
	serverLogMu        sync.Mutex
	serverLogSink      *rotatingJSONLog
	serverLogRef       *log.Logger
	serverLogLevel     atomic.Int32
	desktopLogMu       sync.Mutex
	desktopLogOverride string
	secretPattern      = regexp.MustCompile(`(?i)(api[_-]?key|access[_-]?token|refresh[_-]?token|password|secret|authorization)(\s*[=:]\s*|\s+)(bearer\s+)?([^\s,;]+)|\bsk-[A-Za-z0-9_-]{12,}`)
)

func init() {
	level := int32(serverLogInfo)
	if os.Getenv("ADMAGENT_DEBUG_LOGGING") == "1" {
		level = serverLogDebug
	}
	serverLogLevel.Store(level)
}

func setServerLogLevel(level string) bool {
	switch strings.ToUpper(strings.TrimSpace(level)) {
	case "DEBUG":
		serverLogLevel.Store(serverLogDebug)
	case "INFO":
		serverLogLevel.Store(serverLogInfo)
	case "WARN":
		serverLogLevel.Store(serverLogWarn)
	case "ERROR":
		serverLogLevel.Store(serverLogError)
	default:
		return false
	}
	return true
}

func currentServerLogLevel() string {
	switch serverLogLevel.Load() {
	case serverLogDebug:
		return "DEBUG"
	case serverLogWarn:
		return "WARN"
	case serverLogError:
		return "ERROR"
	default:
		return "INFO"
	}
}

func serverLogRank(level string) int {
	switch level {
	case "DEBUG":
		return serverLogDebug
	case "WARN":
		return serverLogWarn
	case "ERROR":
		return serverLogError
	default:
		return serverLogInfo
	}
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
	desktopLogMu.Lock()
	path := desktopLogOverride
	desktopLogMu.Unlock()
	if path == "" {
		path = os.Getenv("ADMAGENT_DESKTOP_LOG")
	}
	if path == "" {
		return nil
	}
	return []string{path + ".2", path + ".1", path}
}

func setDesktopLogPath(path string) {
	desktopLogMu.Lock()
	desktopLogOverride = path
	desktopLogMu.Unlock()
}

func currentDesktopLogPath() string {
	desktopLogMu.Lock()
	defer desktopLogMu.Unlock()
	if desktopLogOverride != "" {
		return desktopLogOverride
	}
	return os.Getenv("ADMAGENT_DESKTOP_LOG")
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
	if serverLogRank(record.Level) < int(serverLogLevel.Load()) {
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
	switch {
	case strings.HasPrefix(lower, "info "):
		level = "INFO"
	case strings.HasPrefix(lower, "error ") || strings.HasPrefix(lower, "panic:") || strings.Contains(lower, " ! "):
		level = "ERROR"
	case strings.HasPrefix(lower, "warn ") || strings.Contains(lower, " warn ") || strings.Contains(lower, "timeout"):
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
	messageWords := strings.Fields(message)
	cleanWords := messageWords[:0]
	for _, word := range messageWords {
		if !strings.Contains(word, "=") {
			cleanWords = append(cleanWords, word)
		}
	}
	message = strings.Join(cleanWords, " ")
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
	now := time.Now()
	record := serverLogRecord{
		Boot: serverLogBootID, Component: component, Event: "log.message", Level: level, Message: message,
		Origin: "server", PID: os.Getpid(), Process: "admAgent-server", Sequence: serverLogSequence.Add(1),
		Timestamp: now.Format(time.RFC3339Nano), TimestampMS: now.UnixMilli(), Schema: 1, Version: 1,
		Trace: map[string]any{}, Fields: map[string]any{},
	}
	for _, token := range strings.Fields(line) {
		parts := strings.SplitN(token, "=", 2)
		if len(parts) != 2 {
			continue
		}
		key := strings.TrimSpace(parts[0])
		value := strings.Trim(parts[1], "\"',")
		if secretPattern.MatchString(token) {
			continue
		}
		switch key {
		case "session", "session_id":
			record.SessionID = value
			record.Trace["session"] = value
		case "run", "run_id":
			record.RunID = value
			record.Trace["run"] = value
		case "step", "turn":
			if _, err := fmt.Sscanf(value, "%d", &record.Turn); err == nil && record.Turn != 0 {
				record.Trace["turn"] = record.Turn
			} else {
				record.Trace["turn"] = value
			}
		case "evt":
			record.Event = value
		case "src":
			record.Source = value
		case "comp", "component":
			record.Component = value
		case "lvl", "level":
			record.Level = strings.ToUpper(value)
		case "msg", "message":
			record.Message = value
		default:
			record.Fields[key] = value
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
			recordTurn := record.Turn
			if recordTurn == 0 {
				_, _ = fmt.Sscanf(record.traceString("turn"), "%d", &recordTurn)
			}
			if (source != "" && !strings.EqualFold(record.originName(), source) && !strings.EqualFold(record.Source, source)) ||
				(level != "" && !strings.EqualFold(record.Level, level)) ||
				(sessionID != "" && record.SessionID != sessionID) || (turn > 0 && recordTurn != turn) {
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
