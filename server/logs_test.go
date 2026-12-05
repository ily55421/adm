package server

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestServerLogParsesStructuredFieldsAndRedactsSecrets(t *testing.T) {
	record := parseServerLogLine("ERROR agent run failed session_id=s1 run_id=r1 step=7 api_key=sk-12345678901234567890")
	if record.Level != "ERROR" || record.SessionID != "s1" || record.RunID != "r1" || record.Turn != 7 {
		t.Fatalf("record metadata = %+v", record)
	}
	if strings.Contains(record.Message, "12345678901234567890") {
		t.Fatalf("secret leaked in message: %s", record.Message)
	}
	plainSecret := parseServerLogLine("INFO provider api_key=plain-secret-value")
	if strings.Contains(plainSecret.Message, "plain-secret-value") {
		t.Fatalf("plain credential leaked in message: %s", plainSecret.Message)
	}
	if got := parseServerLogLine("run complete without errors").Level; got != "INFO" {
		t.Fatalf("ordinary text classified as %s, want INFO", got)
	}
	if got := parseServerLogLine("INFO llm.stream: request finished idle_timeout_enabled=false stream_outcome=complete").Level; got != "INFO" {
		t.Fatalf("explicit INFO with timeout field classified as %s, want INFO", got)
	}
}

func TestRotatingJSONLogAppendsValidJSONLAndFilters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.jsonl")
	writer, err := openRotatingJSONLog(path)
	if err != nil {
		t.Fatal(err)
	}
	serverLogLevel.Store(serverLogDebug)
	t.Cleanup(func() { serverLogLevel.Store(serverLogInfo) })
	for _, line := range []string{
		"INFO run complete session=s1 step=1",
		"WARN timeout session=s1 step=2",
		"ERROR request failed session=s2 step=2",
	} {
		if _, err := writer.Write([]byte(line + "\n")); err != nil {
			t.Fatal(err)
		}
	}
	_ = writer.file.Close()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var record serverLogRecord
		if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
			t.Fatalf("invalid JSONL record %q: %v", scanner.Text(), err)
		}
	}
	_ = file.Close()
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	records, err := readServerLogRecords([]string{path}, 10, "server", "WARN", "s1", 2)
	if err != nil || len(records) != 1 || records[0].Turn != 2 {
		t.Fatalf("filtered records = %+v, err=%v", records, err)
	}
}

func TestDesktopLogsAreQueryableBySource(t *testing.T) {
	path := filepath.Join(t.TempDir(), "desktop.jsonl")
	serverLogLevel.Store(serverLogDebug)
	t.Cleanup(func() { serverLogLevel.Store(serverLogInfo) })
	data, err := json.Marshal(serverLogRecord{Timestamp: "2026-01-01T00:00:00Z", Source: "desktop", Level: "WARN", Component: "ui", Message: "[PERF] UI event", SessionID: "s1", Turn: 4})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ADMAGENT_DESKTOP_LOG", path)
	records, err := readServerLogRecords(DesktopLogPaths(), 10, "desktop", "WARN", "s1", 4)
	if err != nil || len(records) != 1 || records[0].Component != "ui" {
		t.Fatalf("desktop records=%+v err=%v", records, err)
	}
}

func TestRotatingJSONLogKeepsOneRecordPerLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.jsonl")
	writer, err := openRotatingJSONLog(path)
	if err != nil {
		t.Fatal(err)
	}
	serverLogLevel.Store(serverLogDebug)
	t.Cleanup(func() { serverLogLevel.Store(serverLogInfo) })
	_, _ = writer.Write([]byte("INFO first\n"))
	_, _ = writer.Write([]byte("INFO second\n"))
	_ = writer.file.Close()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(data), "\n"); got != 2 {
		t.Fatalf("JSONL newline count = %d, want 2: %q", got, data)
	}
}

func TestServerLogKeepsWarningsWhenDebugDisabled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.jsonl")
	writer, err := openRotatingJSONLog(path)
	if err != nil {
		t.Fatal(err)
	}
	serverLogLevel.Store(serverLogWarn)
	t.Cleanup(func() { serverLogLevel.Store(serverLogInfo); _ = writer.file.Close() })
	_, _ = writer.Write([]byte("INFO hidden\n"))
	_, _ = writer.Write([]byte("WARN timeout visible\n"))
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "hidden") || !strings.Contains(string(data), "visible") {
		t.Fatalf("debug-off filtering failed: %s", data)
	}
}

func TestRotatingJSONLogRetainsTwoBackupGenerations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.jsonl")
	if err := os.WriteFile(path+".1", []byte("older-generation"), 0o600); err != nil {
		t.Fatal(err)
	}
	writer, err := openRotatingJSONLog(path)
	if err != nil {
		t.Fatal(err)
	}
	serverLogLevel.Store(serverLogDebug)
	t.Cleanup(func() {
		serverLogLevel.Store(serverLogInfo)
		if writer.file != nil {
			_ = writer.file.Close()
		}
	})
	if _, err := writer.Write([]byte("INFO current-generation\n")); err != nil {
		t.Fatal(err)
	}
	writer.size = serverLogMaxBytes
	if _, err := writer.Write([]byte("WARN rotate-now\n")); err != nil {
		t.Fatal(err)
	}
	if writer.file != nil {
		_ = writer.file.Close()
		writer.file = nil
	}
	backup1, err := os.ReadFile(path + ".1")
	if err != nil || !strings.Contains(string(backup1), "current-generation") {
		t.Fatalf("backup .1=%q err=%v", backup1, err)
	}
	backup2, err := os.ReadFile(path + ".2")
	if err != nil || string(backup2) != "older-generation" {
		t.Fatalf("backup .2=%q err=%v", backup2, err)
	}
}

func TestServerLogPathHonorsAbsoluteOverride(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ADMAGENT_LOG_DIR", dir)
	if got, want := ServerLogPath(), filepath.Join(dir, "adm-server.jsonl"); got != want {
		t.Fatalf("ServerLogPath()=%q want %q", got, want)
	}
}
