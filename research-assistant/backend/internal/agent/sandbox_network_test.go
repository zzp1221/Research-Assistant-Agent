package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"research-assistant-backend/internal/models"
	"research-assistant-backend/internal/sandbox"
)

func TestPrepareRuntimeRecordsImagePullFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/capabilities" {
			_, _ = w.Write([]byte(`{"provider":"docker","images":true}`))
			return
		}
		http.Error(w, `{"error":"image_pull_failed: registry unavailable"}`, http.StatusBadGateway)
	}))
	defer server.Close()
	coder := &CoderAgent{Name: "coder_agent", Sandbox: sandbox.NewSandboxClient(server.URL)}
	task := &models.Task{
		Type:     "prepare_runtime",
		Name:     "prepare runtime",
		Inputs:   map[string]any{"workspace_path": t.TempDir()},
		Metadata: map[string]any{},
	}
	if err := coder.prepareRuntime(context.Background(), task); err == nil {
		t.Fatal("expected image preparation failure")
	}
	if task.Status != models.StatusFailed {
		t.Fatalf("status=%s", task.Status)
	}
	missing, ok := task.Metadata["missing_requirements"].([]models.MissingRequirement)
	if !ok || len(missing) != 1 || missing[0].Kind != "image_pull_failed" {
		t.Fatalf("missing=%#v", task.Metadata["missing_requirements"])
	}
	if missing[0].Remediation == "" {
		t.Fatal("missing requirement has no remediation")
	}
}

type recordingNetworkController struct {
	modes []string
	err   error
}

func (c *recordingNetworkController) SetSandboxNetwork(_ context.Context, _ string, mode string) error {
	c.modes = append(c.modes, mode)
	return c.err
}

func TestOpenSandboxNetworkClosesOnExit(t *testing.T) {
	controller := &recordingNetworkController{}
	closeFn, err := openSandboxNetwork(context.Background(), controller, "dk-abcdef", "bridge")
	if err != nil {
		t.Fatal(err)
	}
	closeFn()
	if len(controller.modes) != 2 || controller.modes[0] != "bridge" || controller.modes[1] != "none" {
		t.Fatalf("modes=%v", controller.modes)
	}
}

func TestOpenSandboxNetworkSkipsUnmanagedIDs(t *testing.T) {
	controller := &recordingNetworkController{}
	closeFn, err := openSandboxNetwork(context.Background(), controller, "os-external", "bridge")
	if err != nil {
		t.Fatal(err)
	}
	closeFn()
	if len(controller.modes) != 0 {
		t.Fatalf("unexpected network calls: %v", controller.modes)
	}
}

func TestTaskNeedsNetworkReadsApproval(t *testing.T) {
	if taskNeedsNetwork(&models.Task{}) {
		t.Fatal("task without metadata must not claim network access")
	}
	if !taskNeedsNetwork(&models.Task{Metadata: map[string]any{"network_access": true}}) {
		t.Fatal("approved network task must be detected")
	}
	if taskNeedsNetwork(&models.Task{Metadata: map[string]any{"network_access": false}}) {
		t.Fatal("unapproved task must stay offline")
	}
}

func TestPythonModuleRecoveryStaysInApprovedNetworkWindow(t *testing.T) {
	for _, approved := range []bool{false, true} {
		name := "offline"
		if approved {
			name = "approved"
		}
		t.Run(name, func(t *testing.T) {
			var mu sync.Mutex
			var calls []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch r.URL.Path {
				case "/api/v1/sandboxes/dk-test/network":
					var payload struct {
						Mode string `json:"mode"`
					}
					if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
						t.Error(err)
					}
					calls = append(calls, payload.Mode)
				case "/api/v1/sandboxes/dk-test/commands/stream":
					var payload struct {
						Argv []string `json:"argv"`
						Cmd  []string `json:"cmd"`
					}
					if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
						t.Error(err)
					}
					if len(payload.Argv) == 0 && slices.Contains(payload.Cmd, "install") && slices.Contains(payload.Cmd, "numpy") {
						calls = append(calls, "install")
						_, _ = w.Write([]byte(`{"type":"final","response":{"exit_code":0}}`))
						return
					}
					if len(payload.Argv) != 2 || payload.Argv[1] != "example.py" {
						t.Errorf("missing command: %v", payload.Argv)
						http.Error(w, "invalid command", http.StatusBadRequest)
						return
					}
					calls = append(calls, "run")
					if !slices.Contains(calls, "install") {
						_, _ = w.Write([]byte(`{"type":"final","response":{"exit_code":1,"stderr":"ModuleNotFoundError: No module named 'numpy'"}}`))
						return
					}
					_, _ = w.Write([]byte(`{"type":"final","response":{"exit_code":0,"stdout":"ok"}}`))
				default:
					t.Errorf("unexpected request: %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			workspace := t.TempDir()
			task := &models.Task{
				Inputs:   map[string]any{"workspace_path": workspace, "code_file_path": filepath.Join(workspace, "example.py"), "runtime_session": "dk-test"},
				Metadata: map[string]any{"network_access": approved},
			}
			coder := &CoderAgent{Sandbox: sandbox.NewSandboxClient(server.URL)}
			err := coder.executeCodeInSandbox(context.Background(), task)
			expected := []string{"run"}
			if approved {
				expected = []string{"bridge", "run", "install", "run", "none"}
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(calls, expected) || approved != (err == nil) {
				t.Fatalf("calls=%v, want %v; err=%v", calls, expected, err)
			}
		})
	}
}
