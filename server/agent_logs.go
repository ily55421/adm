package server

import (
	"encoding/json"
	"fmt"
	"path"
	"sort"
	"strings"
	"time"
)

func queryAgentLogs(tc *toolCtx, args map[string]any) (string, bool) {
	max := 50
	if value, ok := numArg(args["lines"]); ok && int(value) > 0 {
		max = int(value)
	}
	if max > 100 {
		max = 100
	}
	source := strings.ToLower(stringArg(args, "source"))
	if source == "" {
		source = "auto"
	}
	level := strings.ToUpper(stringArg(args, "level"))
	sessionID := stringArg(args, "session")
	if sessionID == "" {
		sessionID = stringArg(args, "session_id")
	}
	if sessionID == "" && tc != nil {
		sessionID = tc.sessionID
	}
	runID := stringArg(args, "run")
	workspace := stringArg(args, "workspace")
	turnFilter := stringArg(args, "turn")
	turn := 0
	if value, ok := numArg(args["turn"]); ok {
		turn = int(value)
	}

	var since time.Time
	if raw := stringArg(args, "since"); raw != "" {
		if duration, err := time.ParseDuration(raw); err == nil {
			since = time.Now().Add(-duration)
		} else if parsed, err := time.Parse(time.RFC3339, raw); err == nil {
			since = parsed
		}
	}

	paths := ServerLogPaths()
	switch source {
	case "desktop":
		paths = DesktopLogPaths()
	case "auto", "all":
		paths = append(append([]string{}, ServerLogPaths()...), DesktopLogPaths()...)
	case "panic", "payload", "server", "sidecar":
		paths = ServerLogPaths()
	}
	records, err := readServerLogRecords(paths, 1000, "", "", sessionID, turn)
	if err != nil {
		return fmt.Sprintf("read log: %v", err), true
	}

	patterns := logEventPatterns(args["evt"])
	filtered := make([]serverLogRecord, 0, len(records))
	for _, record := range records {
		switch source {
		case "auto":
			if record.isPayload() {
				continue
			}
		case "all":
		case "panic":
			if !record.isPanic() {
				continue
			}
		case "payload":
			if !record.isPayload() {
				continue
			}
		case "server", "desktop", "sidecar":
			wantSource := source
			if wantSource == "sidecar" {
				wantSource = "server"
			}
			if !strings.EqualFold(record.originName(), wantSource) && !strings.EqualFold(record.Source, wantSource) {
				continue
			}
		}
		if level != "" && !strings.EqualFold(record.Level, level) {
			continue
		}
		if runID != "" && record.RunID != runID && record.traceString("run") != runID && record.traceString("turn") != runID {
			continue
		}
		if workspace != "" {
			workspaceValue := record.traceString("ws")
			if workspaceValue == "" {
				workspaceValue = logFieldString(record.Fields, "workspace", "ws")
			}
			if workspaceValue != workspace && !strings.Contains(workspaceValue, workspace) {
				continue
			}
		}
		if turnFilter != "" && turn == 0 && record.traceString("turn") != turnFilter && fmt.Sprint(record.Turn) != turnFilter {
			continue
		}
		if !since.IsZero() {
			ts, err := time.Parse(time.RFC3339Nano, record.Timestamp)
			if err != nil || ts.Before(since) {
				continue
			}
		}
		if len(patterns) > 0 && !matchLogEvent(record, patterns) {
			continue
		}
		filtered = append(filtered, record)
	}
	truncated := len(filtered) > max
	if truncated {
		filtered = filtered[len(filtered)-max:]
	}
	if len(filtered) == 0 {
		return "No matching log records.", false
	}
	if strings.EqualFold(stringArg(args, "format"), "json") {
		output := make([]serverLogRecord, 0, len(filtered))
		for _, record := range filtered {
			if record.isPanic() {
				record.Fields = nil
				if len(record.Message) > 500 {
					record.Message = firstLine(record.Message, 500)
				}
			}
			output = append(output, record)
		}
		data, err := json.MarshalIndent(output, "", "  ")
		if err != nil {
			return fmt.Sprintf("encode log records: %v", err), true
		}
		return boundToolOutput(string(data)), false
	}

	var b strings.Builder
	for _, record := range filtered {
		event := record.Event
		if event == "" {
			event = record.Component
		}
		trace := record.traceString("turn")
		if trace == "" {
			trace = record.traceString("run")
		}
		message := record.Message
		if record.isPanic() {
			message = firstLine(message, 500)
		}
		fmt.Fprintf(&b, "%s %s %-32s %s %s", record.Timestamp, record.Level, event, trace, message)
		if !record.isPanic() {
			keys := make([]string, 0, len(record.Fields))
			for key := range record.Fields {
				if key == "payload" || key == "raw" || strings.Contains(strings.ToLower(key), "secret") || strings.Contains(strings.ToLower(key), "token") || strings.Contains(strings.ToLower(key), "password") {
					continue
				}
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				fmt.Fprintf(&b, " %s=%s", key, safeLogValue(record.Fields[key]))
			}
		}
		b.WriteByte('\n')
	}
	missingSources := 0
	if (source == "auto" || source == "all") && len(DesktopLogPaths()) == 0 {
		missingSources = 1
	}
	fmt.Fprintf(&b, "\nmissing_sources=%d legacy_lines=0 truncated=%t\n", missingSources, truncated)
	return boundToolOutput(strings.TrimRight(b.String(), "\n")), false
}

func logFieldString(fields map[string]any, keys ...string) string {
	for _, key := range keys {
		if value, ok := fields[key]; ok && value != nil {
			return fmt.Sprint(value)
		}
	}
	return ""
}

func safeLogValue(value any) string {
	text := fmt.Sprint(value)
	return secretPattern.ReplaceAllString(text, "[REDACTED]")
}

func stringArg(args map[string]any, key string) string {
	value, _ := args[key].(string)
	return value
}

func logEventPatterns(value any) []string {
	var out []string
	switch v := value.(type) {
	case string:
		if v != "" {
			out = append(out, v)
		}
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok && s != "" {
				out = append(out, s)
			}
		}
	case []string:
		out = append(out, v...)
	}
	return out
}

func matchLogEvent(record serverLogRecord, patterns []string) bool {
	for _, pattern := range patterns {
		if matched, _ := path.Match(pattern, record.Event); matched {
			return true
		}
	}
	return false
}

func boundToolOutput(value string) string {
	const limit = 48 << 10
	if len(value) <= limit {
		return value
	}
	return value[:limit] + "\n... (truncated)"
}
