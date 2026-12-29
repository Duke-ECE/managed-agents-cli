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

func TestSandboxListFollowsPagesAndKeepsUncertainEntries(t *testing.T) {
	output, err := runAgainst(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/admin/sandboxes" {
			t.Errorf("unexpected API path: %s", r.URL.Path)
		}
		switch r.URL.Query().Get("page_token") {
		case "":
			fmt.Fprint(w, `{"entries":[{"workspace":{"workspace_id":"released","phase":"WORKSPACE_PHASE_RELEASED"}}],"next_page_token":"page-2"}`)
		case "page-2":
			fmt.Fprint(w, `{"entries":[{"workspace":{"workspace_id":"uncertain","phase":"WORKSPACE_PHASE_UNKNOWN"},"sessions":[{"session_id":"sess-test"}]}]}`)
		default:
			http.NotFound(w, r)
		}
	}, "sandbox", "list", "--json")
	if err != nil || strings.Contains(output, `"released"`) || !strings.Contains(output, `"sess-test"`) {
		t.Fatalf("got %q, %v", output, err)
	}
}

func TestSandboxPolicyUsesExpectedRevision(t *testing.T) {
	path := filepath.Join(t.TempDir(), "policy.json")
	if err := os.WriteFile(path, []byte(`{"idle_pause_enabled":true,"idle_timeout_seconds":"60"}`), 0600); err != nil {
		t.Fatal(err)
	}
	output, err := runAgainst(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != "/api/admin/workspace-policy" {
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
		if update.Expected != "3" || update.ID == "" || update.Policy["idle_pause_enabled"] != true {
			t.Error("policy request is missing a revision, request ID, or policy")
		}
		fmt.Fprint(w, `{"revision":{"revision":"4"}}`)
	}, "sandbox", "policy", "set", "--expected-revision", "3", "--file", path)
	if err != nil || !strings.Contains(output, `"4"`) {
		t.Fatalf("got %q, %v", output, err)
	}
}

func TestSandboxCapacityUpdatePreservesLifecycleSettings(t *testing.T) {
	for _, tc := range []struct{ input, encoded string }{{"2", `"2"`}, {"unlimited", `"0"`}} {
		t.Run(tc.input, func(t *testing.T) {
			output, err := runAgainst(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/admin/workspace-policy" {
					t.Errorf("unexpected path: %s", r.URL.Path)
				}
				switch r.Method {
				case http.MethodGet:
					fmt.Fprint(w, `{"current":{"revision":"7","policy":{"idle_pause_enabled":true,"idle_timeout_seconds":"60","max_allocated_instances":"3"}}}`)
				case http.MethodPut:
					var body struct {
						Revision string                     `json:"expected_revision"`
						Policy   map[string]json.RawMessage `json:"policy"`
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					if body.Revision != "7" || string(body.Policy["max_allocated_instances"]) != tc.encoded ||
						string(body.Policy["idle_timeout_seconds"]) != `"60"` || string(body.Policy["idle_pause_enabled"]) != "true" {
						t.Errorf("unexpected policy update: %+v", body)
					}
					fmt.Fprint(w, `{"revision":{"revision":"8"}}`)
				default:
					http.NotFound(w, r)
				}
			}, "sandbox", "policy", "set", "--max-instances", tc.input)
			if err != nil || !strings.Contains(output, `"8"`) {
				t.Fatalf("got %q, %v", output, err)
			}
		})
	}
}
