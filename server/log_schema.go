package server

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

func (r serverLogRecord) MarshalJSON() ([]byte, error) {
	out := make(map[string]any, len(r.Fields)+16)
	put := func(key string, value any, present bool) {
		if present {
			out[key] = value
		}
	}
	put("boot", r.Boot, r.Boot != "")
	put("comp", r.Component, r.Component != "")
	put("evt", r.Event, r.Event != "")
	put("lvl", r.Level, r.Level != "")
	put("msg", r.Message, r.Message != "")
	put("origin", r.Origin, r.Origin != "")
	put("pid", r.PID, r.PID != 0)
	put("proc", r.Process, r.Process != "")
	put("seq", r.Sequence, r.Sequence != 0)
	put("src", r.Source, true)
	put("ts", r.Timestamp, r.Timestamp != "")
	put("ts_ms", r.TimestampMS, r.TimestampMS != 0)
	put("schema", r.Schema, r.Schema != 0)
	put("v", r.Version, r.Version != 0)
	trace := make(map[string]any, len(r.Trace)+3)
	for key, value := range r.Trace {
		trace[key] = value
	}
	if r.SessionID != "" && trace["session"] == nil {
		trace["session"] = r.SessionID
	}
	if r.RunID != "" && trace["run"] == nil {
		trace["run"] = r.RunID
	}
	if r.Turn != 0 && trace["turn"] == nil {
		trace["turn"] = r.Turn
	}
	if len(trace) > 0 {
		out["trace"] = trace
	}
	for key, value := range r.Fields {
		if _, reserved := logReservedFields[key]; !reserved {
			out[key] = value
		}
	}
	return json.Marshal(out)
}

func (r *serverLogRecord) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	decode := func(target any, keys ...string) bool {
		for _, key := range keys {
			if value, ok := raw[key]; ok {
				if json.Unmarshal(value, target) == nil {
					return true
				}
			}
		}
		return false
	}
	var record serverLogRecord
	decode(&record.Boot, "boot")
	decode(&record.Component, "comp", "component")
	decode(&record.Event, "evt", "event")
	decode(&record.Level, "lvl", "level")
	decode(&record.Message, "msg", "message")
	decode(&record.Origin, "origin")
	decode(&record.PID, "pid")
	decode(&record.Process, "proc")
	decode(&record.Sequence, "seq")
	decode(&record.Source, "src", "source")
	decode(&record.Timestamp, "ts", "timestamp")
	decode(&record.TimestampMS, "ts_ms", "timestamp_ms")
	decode(&record.Schema, "schema")
	decode(&record.Version, "v")
	if value, ok := raw["trace"]; ok {
		_ = json.Unmarshal(value, &record.Trace)
	}
	decode(&record.SessionID, "session_id")
	decode(&record.RunID, "run_id")
	decode(&record.Turn, "turn")
	if record.SessionID == "" {
		record.SessionID = record.traceString("session")
	}
	if record.RunID == "" {
		record.RunID = record.traceString("run")
		if record.RunID == "" {
			record.RunID = record.traceString("run_id")
		}
	}
	if record.Turn == 0 {
		turn := record.traceString("turn")
		if parsed, err := strconv.Atoi(turn); err == nil {
			record.Turn = parsed
		}
	}
	record.Fields = make(map[string]any)
	for key, value := range raw {
		if _, known := logReservedFields[key]; known {
			continue
		}
		var decoded any
		if json.Unmarshal(value, &decoded) == nil {
			record.Fields[key] = decoded
		}
	}
	*r = record
	return nil
}

var logReservedFields = map[string]struct{}{
	"boot": {}, "comp": {}, "component": {}, "evt": {}, "event": {}, "lvl": {}, "level": {},
	"msg": {}, "message": {}, "origin": {}, "pid": {}, "proc": {}, "seq": {}, "src": {}, "source": {},
	"ts": {}, "timestamp": {}, "ts_ms": {}, "timestamp_ms": {}, "schema": {}, "v": {}, "trace": {},
	"session_id": {}, "run_id": {}, "turn": {},
}

func (r serverLogRecord) traceString(key string) string {
	if r.Trace == nil || r.Trace[key] == nil {
		return ""
	}
	return fmt.Sprint(r.Trace[key])
}

func (r serverLogRecord) originName() string {
	if r.Origin != "" {
		return r.Origin
	}
	return r.Source
}

func (r serverLogRecord) isPanic() bool {
	if strings.Contains(strings.ToLower(r.Event), "panic") || strings.HasPrefix(strings.ToLower(r.Message), "panic:") || r.originName() == "panic" {
		return true
	}
	_, ok := r.Fields["panic"]
	return ok
}

func (r serverLogRecord) isPayload() bool {
	if strings.EqualFold(r.Event, "payload") || strings.EqualFold(r.originName(), "payload") {
		return true
	}
	_, payload := r.Fields["payload"]
	_, raw := r.Fields["raw"]
	return payload || raw
}
