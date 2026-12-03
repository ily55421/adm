package server

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestObservedStructuredLogSchemaAndTraceRoundTrip(t *testing.T) {
	raw := []byte(`{"boot":"b1","comp":"agent.turn","evt":"agent.turn.start","lvl":"INFO","msg":"Agent turn started","origin":"server","pid":9,"proc":"admAgent-server","seq":40,"src":"internal/agent/coordinator.go:1","ts":"2026-12-03T17:14:22Z","ts_ms":1796289262000,"v":1,"trace":{"ws":"w1","session":"s1","turn":"t_actual"},"model":"fake-model","queue_ms":0}`)
	var record serverLogRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	if record.Event != "agent.turn.start" || record.traceString("turn") != "t_actual" || record.SessionID != "s1" || record.Origin != "server" || record.Fields["model"] != "fake-model" {
		t.Fatalf("decoded structured event = %+v", record)
	}
	encoded, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	var roundTrip map[string]any
	if err := json.Unmarshal(encoded, &roundTrip); err != nil {
		t.Fatal(err)
	}
	if roundTrip["evt"] != "agent.turn.start" || roundTrip["session_id"] != nil || roundTrip["model"] != "fake-model" {
		t.Fatalf("0.4.9 JSON shape was not preserved: %s", encoded)
	}
}

func TestAgentLogsUseEventTracePayloadAndPanicSemantics(t *testing.T) {
	root := t.TempDir()
	t.Setenv("ADMAGENT_LOG_DIR", root)
	t.Setenv("ADMAGENT_DESKTOP_LOG", "")
	setDesktopLogPath("")
	t.Cleanup(func() { setDesktopLogPath("") })
	path := ServerLogPath()
	records := []serverLogRecord{
		{Boot: "b", Component: "agent.turn", Event: "agent.turn.start", Level: "INFO", Message: "Agent turn started", Origin: "server", Sequence: 1, Timestamp: "2026-12-03T17:14:22Z", Trace: map[string]any{"ws": "w1", "session": "s1", "turn": "t_real-uuid"}, Fields: map[string]any{"model": "fake-model", "queue_ms": 0}},
		{Boot: "b", Component: "http", Event: "http.payload", Level: "DEBUG", Message: "HTTP payload", Origin: "server", Sequence: 2, Timestamp: "2026-12-03T17:14:23Z", Trace: map[string]any{"session": "s1"}, Fields: map[string]any{"payload": map[string]any{"body": "private-body"}}},
		{Boot: "b", Component: "agent", Event: "agent.panic", Level: "ERROR", Message: "panic: recovered", Origin: "server", Sequence: 3, Timestamp: "2026-12-03T17:14:24Z", Trace: map[string]any{"session": "s1", "turn": "t_panic"}, Fields: map[string]any{"stack": "SENSITIVE-STACK"}},
	}
	var data []byte
	for _, record := range records {
		line, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		data = append(data, line...)
		data = append(data, '\n')
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	tc := &toolCtx{sessionID: "s1"}
	compact, failed := queryAgentLogs(tc, map[string]any{"source": "server", "evt": []any{"agent.turn.*"}})
	if failed || !strings.Contains(compact, "agent.turn.start") || !strings.Contains(compact, "t_real-uuid") || !strings.Contains(compact, "model=fake-model") || strings.Contains(compact, "t_s1") {
		t.Fatalf("event/trace compact output = %q, failed=%v", compact, failed)
	}
	noMessageMatch, failed := queryAgentLogs(tc, map[string]any{"source": "server", "evt": []any{"Agent turn started"}})
	if failed || noMessageMatch != "No matching log records." {
		t.Fatalf("evt must match only event identifiers, got %q failed=%v", noMessageMatch, failed)
	}
	defaultOutput, failed := queryAgentLogs(tc, map[string]any{"source": "server"})
	if failed || strings.Contains(defaultOutput, "private-body") {
		t.Fatalf("default source leaked payload: %q failed=%v", defaultOutput, failed)
	}
	payloadOutput, failed := queryAgentLogs(tc, map[string]any{"source": "payload", "format": "json"})
	if failed || !strings.Contains(payloadOutput, "private-body") {
		t.Fatalf("explicit payload source missing requested payload: %q failed=%v", payloadOutput, failed)
	}
	panicOutput, failed := queryAgentLogs(tc, map[string]any{"source": "panic"})
	if failed || !strings.Contains(panicOutput, "panic: recovered") || strings.Contains(panicOutput, "SENSITIVE-STACK") {
		t.Fatalf("panic source did not reduce record to a summary: %q failed=%v", panicOutput, failed)
	}
}

func TestServerLogEmitterPreservesTurnUUIDAndEventName(t *testing.T) {
	line := parseServerLogLine("agent.turn: Agent turn started evt=agent.turn.start session_id=session-1 run_id=run-1 turn=t_01234567-89ab-cdef-0123-456789abcdef model=fake")
	if line.Event != "agent.turn.start" || line.Component != "agent.turn" || line.traceString("session") != "session-1" || line.traceString("run") != "run-1" || line.traceString("turn") != "t_01234567-89ab-cdef-0123-456789abcdef" || line.Message != "Agent turn started" || line.Fields["model"] != "fake" {
		t.Fatalf("structured event/trace parse = %+v", line)
	}
}
