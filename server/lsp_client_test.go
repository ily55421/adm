package server

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestLSPHelperProcess(t *testing.T) {
	if os.Getenv("ADM_LSP_HELPER_PROCESS") != "1" {
		return
	}
	reader := bufio.NewReader(os.Stdin)
	for {
		length := 0
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			if strings.TrimSpace(line) == "" {
				break
			}
			if strings.HasPrefix(strings.ToLower(line), "content-length:") {
				length, _ = strconv.Atoi(strings.TrimSpace(strings.SplitN(line, ":", 2)[1]))
			}
		}
		if length <= 0 {
			continue
		}
		body := make([]byte, length)
		if _, err := io.ReadFull(reader, body); err != nil {
			return
		}
		var message struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				RootURI          string `json:"rootUri"`
				WorkspaceFolders []struct {
					URI string `json:"uri"`
				} `json:"workspaceFolders"`
				TextDocument struct {
					URI string `json:"uri"`
				} `json:"textDocument"`
			} `json:"params"`
		}
		if json.Unmarshal(body, &message) != nil {
			continue
		}
		if message.Method == "initialize" {
			if path := os.Getenv("ADM_LSP_HELPER_INIT_LOG"); path != "" {
				folder := ""
				if len(message.Params.WorkspaceFolders) > 0 {
					folder = message.Params.WorkspaceFolders[0].URI
				}
				file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
				if err == nil {
					_, _ = fmt.Fprintf(file, "%s|%s\n", message.Params.RootURI, folder)
					_ = file.Close()
				}
			}
			if message.ID != nil {
				if os.Getenv("ADM_LSP_HELPER_REJECT") == "1" {
					if path := os.Getenv("ADM_LSP_HELPER_PID"); path != "" {
						_ = os.WriteFile(path, []byte(strconv.Itoa(os.Getpid())), 0o600)
					}
					response, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(message.ID), "error": map[string]any{"code": -32002, "message": "fixture initialize rejected"}})
					fmt.Fprintf(os.Stdout, "Content-Length: %d\r\n\r\n", len(response))
					_, _ = os.Stdout.Write(response)
					if late := os.Getenv("ADM_LSP_HELPER_LATE_MARKER"); late != "" {
						time.Sleep(700 * time.Millisecond)
						_ = os.WriteFile(late, []byte("still alive"), 0o600)
					}
					return
				}
				response, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(message.ID), "result": map[string]any{}})
				fmt.Fprintf(os.Stdout, "Content-Length: %d\r\n\r\n", len(response))
				_, _ = os.Stdout.Write(response)
			}
		}
		if message.Method == "textDocument/didOpen" {
			if path := os.Getenv("ADM_LSP_HELPER_LOG"); path != "" {
				file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
				if err == nil {
					_, _ = fmt.Fprintln(file, message.Params.TextDocument.URI)
					_ = file.Close()
				}
			}
			params, _ := json.Marshal(map[string]any{
				"uri": message.Params.TextDocument.URI,
				"diagnostics": []any{map[string]any{
					"range":    map[string]any{"start": map[string]any{"line": 0, "character": 0}, "end": map[string]any{"line": 0, "character": 1}},
					"severity": 1, "message": "fixture non-empty diagnostic", "source": "lsp-test-helper",
				}},
			})
			notification, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "textDocument/publishDiagnostics", "params": json.RawMessage(params)})
			fmt.Fprintf(os.Stdout, "Content-Length: %d\r\n\r\n", len(notification))
			_, _ = os.Stdout.Write(notification)
		}
	}
}

func waitForLSPTest(t *testing.T, description string, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if ready() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", description)
}

func TestLSPHTTPStartNestedModuleRestartAndDiagnostics(t *testing.T) {
	root := t.TempDir()
	nested := filepath.Join(root, "nested")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.test/root\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, "go.mod"), []byte("module example.test/nested\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(nested, "main.go")
	if err := os.WriteFile(file, []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	logPath := filepath.Join(t.TempDir(), "opened.log")
	initLogPath := filepath.Join(t.TempDir(), "initialize.log")
	t.Setenv("ADMAGENT_DATA_DIR", t.TempDir())
	t.Setenv("ADM_LSP_HELPER_PROCESS", "1")
	t.Setenv("ADM_LSP_HELPER_LOG", logPath)
	t.Setenv("ADM_LSP_HELPER_INIT_LOG", initLogPath)
	index := -1
	for i := range lspSpecs {
		if lspSpecs[i].Name == "gopls" {
			index = i
			break
		}
	}
	if index < 0 {
		t.Fatal("gopls spec missing")
	}
	original := lspSpecs[index]
	lspSpecs[index].Command = os.Args[0]
	lspSpecs[index].Args = []string{"-test.run=^TestLSPHelperProcess$"}
	t.Cleanup(func() { lspSpecs[index] = original })

	ws := &workspace{Path: root, lsp: newLSPManager()}
	server := &Server{}
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest("POST", "/", strings.NewReader(`{"name":"gopls","path":"nested/main.go"}`))
	request.Header.Set("Content-Type", "application/json")
	server.lspStart(recorder, request, ws, "")
	if recorder.Code != 200 {
		t.Fatalf("lspStart status = %d, want 200", recorder.Code)
	}
	waitForLSPTest(t, "gopls helper start", func() bool {
		ws.lsp.mu.Lock()
		defer ws.lsp.mu.Unlock()
		return ws.lsp.clients["gopls"] != nil
	})
	defer ws.lsp.stopAll()

	ws.lsp.mu.Lock()
	client := ws.lsp.clients["gopls"]
	ws.lsp.mu.Unlock()
	if client.root != nested {
		t.Fatalf("HTTP relative path selected root %q, want nested module %q", client.root, nested)
	}
	client.openDocumentOnce(file)
	waitForLSPTest(t, "initial didOpen", func() bool {
		data, err := os.ReadFile(logPath)
		return err == nil && len(strings.Fields(string(data))) >= 1
	})
	waitForLSPTest(t, "initial non-empty diagnostics", func() bool {
		return len(collectDiagnostics(client, fileURI(file))) > 0
	})
	if got := collectDiagnostics(client, fileURI(file))[0].Message; got != "fixture non-empty diagnostic" {
		t.Fatalf("initial diagnostic = %q, want fixture non-empty diagnostic", got)
	}

	old := client
	restartRecorder := httptest.NewRecorder()
	restartRequest := httptest.NewRequest("POST", "/", nil)
	(&Server{}).routeLSP(restartRecorder, restartRequest, ws, []string{"gopls", "restart"})
	if restartRecorder.Code != 200 {
		t.Fatalf("explicit restart status = %d, want 200", restartRecorder.Code)
	}
	waitForLSPTest(t, "replayed didOpen after restart", func() bool {
		data, err := os.ReadFile(logPath)
		return err == nil && len(strings.Fields(string(data))) >= 2
	})
	ws.lsp.mu.Lock()
	restarted := ws.lsp.clients["gopls"]
	ws.lsp.mu.Unlock()
	if restarted == nil || restarted.root != nested {
		t.Fatalf("restart root = %v, want preserved nested module %q", restarted, nested)
	}
	waitForLSPTest(t, "non-empty diagnostics after restart", func() bool {
		return len(collectDiagnostics(restarted, fileURI(file))) > 0
	})
	if got := collectDiagnostics(restarted, fileURI(file))[0].Message; got != "fixture non-empty diagnostic" {
		t.Fatalf("restarted diagnostic = %q, want fixture non-empty diagnostic", got)
	}
	if old.cmd.ProcessState == nil {
		t.Fatal("old LSP process was not reaped during restart")
	}
	initLog, err := os.ReadFile(initLogPath)
	if err != nil {
		t.Fatalf("read initialize log: %v", err)
	}
	wantRoot := fileURI(nested) + "|" + fileURI(nested)
	if got := strings.Fields(string(initLog)); len(got) != 2 || got[0] != wantRoot || got[1] != wantRoot {
		t.Fatalf("initialize rootUri/workspaceFolders log = %q, want two %q entries", initLog, wantRoot)
	}
}

func TestLSPInitializeRejectionReapsProcess(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.test/reject\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pidPath := filepath.Join(t.TempDir(), "rejected.pid")
	latePath := filepath.Join(t.TempDir(), "late-marker")
	t.Setenv("ADMAGENT_DATA_DIR", t.TempDir())
	t.Setenv("ADM_LSP_HELPER_PROCESS", "1")
	t.Setenv("ADM_LSP_HELPER_REJECT", "1")
	t.Setenv("ADM_LSP_HELPER_PID", pidPath)
	t.Setenv("ADM_LSP_HELPER_LATE_MARKER", latePath)
	ws := &workspace{Path: root, lsp: newLSPManager()}
	spec := lspSpec{Name: "lsp-reject-helper", Command: os.Args[0], Args: []string{"-test.run=^TestLSPHelperProcess$"}, Root: root}
	if _, err := createLSPClient(ws, spec); err == nil || !strings.Contains(err.Error(), "fixture initialize rejected") {
		t.Fatalf("createLSPClient error = %v, want initialize rejection", err)
	}
	if _, err := os.Stat(pidPath); err != nil {
		t.Fatalf("helper did not reach initialize rejection: %v", err)
	}
	time.Sleep(900 * time.Millisecond)
	if _, err := os.Stat(latePath); !os.IsNotExist(err) {
		t.Fatalf("rejected helper survived cleanup and wrote late marker (stat err %v)", err)
	}
}
