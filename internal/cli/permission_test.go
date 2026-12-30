package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Duke-ECE/managed-agents-cli/internal/platform"
)

func permissionTestAPI(t *testing.T, handler http.HandlerFunc) (platform.Auth, platform.API) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	auth := platform.Auth{
		Config: platform.Config{APIURL: server.URL},
		Store:  testStore{platform.Session{AccessToken: "user-token", ExpiresAt: time.Now().Add(time.Hour)}},
	}
	return auth, platform.API{Auth: auth}
}

func TestSessionsCreatePermission(t *testing.T) {
	var body map[string]any
	auth, api := permissionTestAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/sessions" {
			http.NotFound(w, r)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		_, _ = io.WriteString(w, `{"session_id":"s-1"}`)
	})
	var out, errOut bytes.Buffer
	err := run(context.Background(), []string{
		"sessions", "create", "--agent", "a-1", "--workspace", "ws-1", "--permission", "read-only",
	}, auth, api, strings.NewReader(""), &out, &errOut)
	if err != nil {
		t.Fatal(err)
	}
	if body["agent_id"] != "a-1" || body["workspace_id"] != "ws-1" || body["permission_mode"] != "read-only" {
		t.Fatalf("create body = %+v", body)
	}
	if !strings.Contains(out.String(), "s-1") {
		t.Fatalf("output = %q", out.String())
	}
}

func TestSessionsCreateOmitsDefaultPermission(t *testing.T) {
	var body map[string]any
	auth, api := permissionTestAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/sessions" {
			http.NotFound(w, r)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		_, _ = io.WriteString(w, `{"session_id":"s-1"}`)
	})
	var out, errOut bytes.Buffer
	if err := run(context.Background(), []string{"sessions", "create", "--agent", "a-1"}, auth, api, strings.NewReader(""), &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if _, ok := body["permission_mode"]; ok {
		t.Fatalf("default permission should be omitted from old-server-compatible create: %+v", body)
	}
}

func TestSessionsListShowsPermission(t *testing.T) {
	auth, api := permissionTestAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/sessions" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"sessions":[{"id":"s-1","title":"Chat","status":"active","permission_mode":"read-only","agent_id":"a-1","last_active":"2026-12-30T00:00:00Z"}]}`)
	})
	var out, errOut bytes.Buffer
	if err := run(context.Background(), []string{"sessions", "list"}, auth, api, strings.NewReader(""), &out, &errOut); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	if !strings.Contains(text, "PERMISSION") || !strings.Contains(text, "read-only") {
		t.Fatalf("list does not include permission: %q", text)
	}
}

func TestSessionsInfoAndPermissionRoutes(t *testing.T) {
	patchBody := map[string]any{}
	auth, api := permissionTestAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/sessions/s-1":
			_, _ = io.WriteString(w, `{"session":{"id":"s-1","permission_mode":"read-only","status":"active"}}`)
		case r.Method == http.MethodPatch && r.URL.Path == "/api/sessions/s-1/permission":
			if err := json.NewDecoder(r.Body).Decode(&patchBody); err != nil {
				t.Error(err)
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	})
	var out, errOut bytes.Buffer
	if err := run(context.Background(), []string{"sessions", "info", "s-1"}, auth, api, strings.NewReader(""), &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "read-only") {
		t.Fatalf("info output = %q", out.String())
	}
	out.Reset()
	if err := run(context.Background(), []string{"sessions", "permission", "s-1", "workspace-write"}, auth, api, strings.NewReader(""), &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if patchBody["permission_mode"] != "workspace-write" {
		t.Fatalf("permission patch body = %+v", patchBody)
	}
}

func TestChatNewSessionPermission(t *testing.T) {
	var body map[string]any
	auth, api := permissionTestAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/sessions":
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			_, _ = io.WriteString(w, `{"session_id":"s-1"}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/sessions/s-1/messages":
			_, _ = io.WriteString(w, "event: text_delta\ndata: {\"delta\":\"Hello\"}\n\nevent: done\ndata: {}\n\n")
		default:
			http.NotFound(w, r)
		}
	})
	var out, errOut bytes.Buffer
	if err := run(context.Background(), []string{"chat", "--agent", "a-1", "--permission", "read-only", "Hello"}, auth, api, strings.NewReader(""), &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if body["permission_mode"] != "read-only" {
		t.Fatalf("chat create body = %+v", body)
	}
	if out.String() != "Hello\n" || !strings.Contains(errOut.String(), "s-1") {
		t.Fatalf("chat output=%q stderr=%q", out.String(), errOut.String())
	}
}

func TestPermissionValidationBeforeRequest(t *testing.T) {
	for _, args := range [][]string{
		{"sessions", "create", "--agent", "a-1", "--permission", "full-access"},
		{"sessions", "permission", "s-1", "full-access"},
		{"chat", "--agent", "a-1", "--permission", "full-access", "Hello"},
	} {
		var out, errOut bytes.Buffer
		err := run(context.Background(), args, platform.Auth{}, platform.API{}, strings.NewReader(""), &out, &errOut)
		if err == nil || !strings.Contains(err.Error(), "read-only or workspace-write") {
			t.Errorf("%v: error = %v", args, err)
		}
	}
}

func TestChatPermissionRequiresNewSession(t *testing.T) {
	var out, errOut bytes.Buffer
	err := run(context.Background(), []string{"chat", "--session", "s-1", "--permission", "read-only", "Hello"}, platform.Auth{}, platform.API{}, strings.NewReader(""), &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "usage: polyagent chat") {
		t.Fatalf("error = %v", err)
	}
}
