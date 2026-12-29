package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Duke-ECE/managed-agents-cli/internal/platform"
)

func runAgainst(t *testing.T, handler http.HandlerFunc, args ...string) (string, error) {
	t.Helper()
	server := httptest.NewServer(handler)
	defer server.Close()
	auth := platform.Auth{
		Config: platform.Config{APIURL: server.URL},
		Store:  testStore{platform.Session{AccessToken: "test-user-token", ExpiresAt: time.Now().Add(time.Hour)}},
	}
	var out bytes.Buffer
	err := run(context.Background(), args, auth, platform.API{Auth: auth}, strings.NewReader(""), &out, &bytes.Buffer{})
	return out.String(), err
}

func TestChatSelectsWorkspaceAndStreamsToolEvents(t *testing.T) {
	output, err := runAgainst(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/sessions":
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if body["workspace_id"] != "ws" || body["agent_id"] != "agent" {
				t.Errorf("wrong binding: %v", body)
			}
			fmt.Fprint(w, `{"session_id":"sess-test"}`)
		case "/api/sessions/sess-test/messages":
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "event: tool_result\ndata: {\"output\":\"marker\"}\n\nevent: done\ndata: {}\n\n")
		default:
			http.NotFound(w, r)
		}
	}, "chat", "--agent", "agent", "--workspace", "ws", "--events", "hello")
	if err != nil || !strings.Contains(output, `"session_id":"sess-test"`) ||
		!strings.Contains(output, `"event":"tool_result"`) || !strings.Contains(output, `"event":"done"`) {
		t.Fatalf("got %q, %v", output, err)
	}
}

func TestSandboxReleaseWaitsForOperationWithWorkspaceGeneration(t *testing.T) {
	output, err := runAgainst(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/sessions/sess-test/workspace":
			fmt.Fprint(w, `{"workspace":{"generation":"14"}}`)
		case "/api/sessions/sess-test/workspace/actions":
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if body["generation"] != "14" || body["action"] != "release" || body["request_id"] == "" {
				t.Errorf("invalid action request: %v", body)
			}
			w.WriteHeader(http.StatusAccepted)
			fmt.Fprint(w, `{"operation":{"operation_id":"op","state":"WORKSPACE_OPERATION_STATE_PENDING"}}`)
		case "/api/sessions/sess-test/workspace/operations/op":
			fmt.Fprint(w, `{"operation":{"operation_id":"op","state":"WORKSPACE_OPERATION_STATE_SUCCEEDED"}}`)
		default:
			http.NotFound(w, r)
		}
	}, "sandbox", "release", "--wait", "--yes", "sess-test")
	if err != nil || !strings.Contains(output, "WORKSPACE_OPERATION_STATE_SUCCEEDED") {
		t.Fatalf("got %q, %v", output, err)
	}
}

func TestSandboxListUsesOwnerUsageEndpoint(t *testing.T) {
	handler := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/sandboxes/usage" {
			t.Errorf("unexpected API path: %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `{
			"entries": [
				{"title":"Recent chat","workspace":{"workspace_id":"ws-1","phase":"WORKSPACE_PHASE_READY","save_state":"WORKSPACE_SAVE_STATE_SAVED","active_tasks":"2"},"sessions":[{"session_id":"sess-a","title":"Recent chat"}]},
				{"workspace":{"workspace_id":"ws-2","phase":"WORKSPACE_PHASE_SLEEPING","save_state":"WORKSPACE_SAVE_STATE_NEVER_SAVED"},"sessions":[]},
				{"workspace":{"workspace_id":"ws-3","phase":"WORKSPACE_PHASE_RELEASED","save_state":"WORKSPACE_SAVE_STATE_SAVED"},"sessions":[]}
			],
			"counts":{"current":"2","running":"1","sleeping":"1","transitioning":"0","needs_inspection":"0","files_saved":"2","active_tasks":"2"}
		}`)
	}
	output, err := runAgainst(t, handler, "sandbox", "list", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Entries []struct {
			Title     string         `json:"title"`
			Workspace map[string]any `json:"workspace"`
		} `json:"entries"`
		Counts map[string]int `json:"counts"`
	}
	if err := json.Unmarshal([]byte(output), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Entries) != 2 || result.Entries[0].Title != "Recent chat" || result.Entries[0].Workspace["workspace_id"] != "ws-1" {
		t.Fatalf("unexpected entries: %s", output)
	}
	if result.Counts["current"] != 2 || result.Counts["running"] != 1 || result.Counts["sleeping"] != 1 ||
		result.Counts["files_saved"] != 2 || result.Counts["active_tasks"] != 2 {
		t.Fatalf("unexpected counts: %+v", result.Counts)
	}
	filtered, err := runAgainst(t, handler, "sandbox", "list", "--json", "--status", "running")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(filtered), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Entries) != 1 || result.Entries[0].Workspace["workspace_id"] != "ws-1" {
		t.Fatalf("status filter did not select the running sandbox: %s", filtered)
	}
}

func TestSandboxPolicyUsesExpectedRevision(t *testing.T) {
	path := filepath.Join(t.TempDir(), "policy.json")
	if err := os.WriteFile(path, []byte(`{"idle_pause_enabled":true,"idle_timeout_seconds":"45","sleep_retention_seconds":"3600"}`), 0600); err != nil {
		t.Fatal(err)
	}
	output, err := runAgainst(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != "/api/sandboxes/policy" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		var update struct {
			Expected string         `json:"expected_revision"`
			ID       string         `json:"request_id"`
			Policy   map[string]any `json:"policy"`
		}
		if err := json.NewDecoder(r.Body).Decode(&update); err != nil {
			t.Error(err)
		}
		if update.Expected != "3" || update.ID == "" || update.Policy["idle_pause_enabled"] != true ||
			update.Policy["idle_timeout_seconds"] != "45" || update.Policy["sleep_retention_seconds"] != "3600" {
			t.Error("policy request is missing a revision, request ID, or policy")
		}
		fmt.Fprint(w, `{"revision":{"revision":"4"}}`)
	}, "sandbox", "policy", "set", "--expected-revision", "3", "--file", path)
	if err != nil || !strings.Contains(output, `"4"`) {
		t.Fatalf("got %q, %v", output, err)
	}
}
