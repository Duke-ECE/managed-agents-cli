package cli

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/Duke-ECE/managed-agents-cli/internal/platform"
)

const (
	ownedWorkspacesPath = "/api/workspaces"
	ownerSessionsPath   = "/api/sessions"
	sandboxPolicyPath   = "/api/sandboxes/policy"
)

// Both directory endpoints can omit their repeated field on an empty page.
func readWorkspacePages(ctx context.Context, api platform.API, path, field string) ([]json.RawMessage, error) {
	rows := []json.RawMessage{}
	cursor := ""
	seen := map[string]bool{}
	for {
		query := url.Values{"page_token": {cursor}}
		data, err := api.JSON(ctx, http.MethodGet, path+"?"+query.Encode(), nil)
		if err != nil {
			return nil, err
		}
		var page map[string]json.RawMessage
		if err := json.Unmarshal(data, &page); err != nil {
			return nil, err
		}
		if raw := page[field]; len(raw) > 0 {
			var batch []json.RawMessage
			if err := json.Unmarshal(raw, &batch); err != nil {
				return nil, err
			}
			rows = append(rows, batch...)
		}
		cursor = ""
		if raw := page["next_page_token"]; len(raw) > 0 {
			if err := json.Unmarshal(raw, &cursor); err != nil {
				return nil, err
			}
		}
		if cursor == "" {
			return rows, nil
		}
		if seen[cursor] {
			return nil, errors.New("workspace listing repeated a pagination cursor")
		}
		seen[cursor] = true
	}
}

func workspaces(ctx context.Context, args []string, api platform.API, out, errOut io.Writer) error {
	flags := flag.NewFlagSet("workspaces list", flag.ContinueOnError)
	flags.SetOutput(errOut)
	asJSON := flags.Bool("json", false, "print JSON")
	if len(args) == 0 || args[0] != "list" {
		return errors.New("usage: polyagent workspaces list [--json]")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("usage: polyagent workspaces list [--json]")
	}
	rows, err := readWorkspacePages(ctx, api, ownedWorkspacesPath, "workspaces")
	if err != nil {
		return err
	}
	payload := map[string][]json.RawMessage{"workspaces": rows}
	if *asJSON {
		return json.NewEncoder(out).Encode(payload)
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return renderList(data, "workspaces", []string{"WORKSPACE", "TITLE"}, []string{"workspace_id", "title"}, out)
}

type sandboxWorkspace struct {
	ID          string `json:"workspace_id"`
	Generation  string `json:"generation"`
	Phase       string `json:"phase"`
	SaveState   string `json:"save_state"`
	ActiveTasks string `json:"active_tasks"`
}

type sandboxSession struct {
	SessionID string `json:"session_id"`
	Title     string `json:"title,omitempty"`
	Status    string `json:"status,omitempty"`
}

type sandboxEntry struct {
	key       string
	workspace sandboxWorkspace
	raw       json.RawMessage
	sessions  []sandboxSession
}

func sandboxStatus(phase string) string {
	switch phase {
	case "WORKSPACE_PHASE_READY", "WORKSPACE_PHASE_BUSY":
		return "running"
	case "WORKSPACE_PHASE_SLEEPING":
		return "sleeping"
	case "WORKSPACE_PHASE_PROVISIONING", "WORKSPACE_PHASE_RESTORING", "WORKSPACE_PHASE_PAUSING",
		"WORKSPACE_PHASE_RESUMING", "WORKSPACE_PHASE_ARCHIVING", "WORKSPACE_PHASE_RELEASING":
		return "transitioning"
	case "WORKSPACE_PHASE_ABSENT", "WORKSPACE_PHASE_RELEASED":
		return "inactive"
	}
	return "needs-inspection"
}

type cliSession struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"`
}

func readSessionPages(ctx context.Context, api platform.API) ([]cliSession, error) {
	sessions := []cliSession{}
	offset := 0
	for {
		data, err := api.JSON(ctx, http.MethodGet, ownerSessionsPath+"?limit=50&offset="+strconv.Itoa(offset), nil)
		if err != nil {
			return nil, err
		}
		var page struct {
			Sessions []cliSession `json:"sessions"`
			HasMore  bool         `json:"has_more"`
		}
		if err := json.Unmarshal(data, &page); err != nil {
			return nil, err
		}
		sessions = append(sessions, page.Sessions...)
		if !page.HasMore || len(page.Sessions) == 0 {
			return sessions, nil
		}
		offset += len(page.Sessions)
	}
}

func sandboxList(ctx context.Context, args []string, api platform.API, out, errOut io.Writer) error {
	flags := flag.NewFlagSet("sandbox list", flag.ContinueOnError)
	flags.SetOutput(errOut)
	filter := flags.String("status", "current", "current, running, sleeping, transitioning, or needs-inspection")
	asJSON := flags.Bool("json", false, "print JSON, including workspace fields and linked sessions")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || !slices.Contains([]string{"current", "running", "sleeping", "transitioning", "needs-inspection"}, *filter) {
		return errors.New("usage: polyagent sandbox list [--status <filter>] [--json]")
	}
	sessions, err := readSessionPages(ctx, api)
	if err != nil {
		return err
	}
	entries := map[string]*sandboxEntry{}
	order := make([]string, 0)
	failures := 0
	var lastErr error
	for _, session := range sessions {
		raw, err := api.JSON(ctx, http.MethodGet, workspacePath(session.ID), nil)
		if err != nil {
			failures++
			lastErr = err
			continue
		}
		var response struct {
			Workspace json.RawMessage `json:"workspace"`
		}
		if err := json.Unmarshal(raw, &response); err != nil || len(response.Workspace) == 0 || string(response.Workspace) == "null" {
			failures++
			lastErr = errors.New("workspace status is unavailable")
			continue
		}
		var workspace sandboxWorkspace
		if err := json.Unmarshal(response.Workspace, &workspace); err != nil {
			return err
		}
		key := workspace.ID
		if key == "" {
			key = session.ID
		}
		entry := entries[key]
		if entry == nil {
			entry = &sandboxEntry{key: key, workspace: workspace, raw: response.Workspace}
			entries[key] = entry
			order = append(order, key)
		}
		entry.sessions = append(entry.sessions, sandboxSession{SessionID: session.ID, Title: session.Title, Status: session.Status})
	}
	if len(sessions) > 0 && len(entries) == 0 && lastErr != nil {
		return lastErr
	}
	if failures > 0 {
		fmt.Fprintf(errOut, "warning: %d workspace status requests failed\n", failures)
	}
	counts := map[string]int{"current": 0, "running": 0, "sleeping": 0, "transitioning": 0, "needs_inspection": 0, "files_saved": 0, "active_tasks": 0}
	shown := make([]*sandboxEntry, 0, len(order))
	for _, key := range order {
		entry := entries[key]
		status := sandboxStatus(entry.workspace.Phase)
		if status != "inactive" {
			counts["current"]++
			if status == "needs-inspection" {
				counts["needs_inspection"]++
			} else {
				counts[status]++
			}
		}
		if entry.workspace.SaveState == "WORKSPACE_SAVE_STATE_SAVED" {
			counts["files_saved"]++
		}
		if tasks, err := strconv.Atoi(entry.workspace.ActiveTasks); err == nil && tasks > 0 {
			counts["active_tasks"] += tasks
		}
		if *filter == "current" {
			if status == "inactive" {
				continue
			}
		} else if status != *filter {
			continue
		}
		shown = append(shown, entry)
	}
	if *asJSON {
		type jsonEntry struct {
			Workspace json.RawMessage  `json:"workspace"`
			Sessions  []sandboxSession `json:"sessions,omitempty"`
		}
		rows := make([]jsonEntry, 0, len(shown))
		for _, entry := range shown {
			rows = append(rows, jsonEntry{Workspace: entry.raw, Sessions: entry.sessions})
		}
		return json.NewEncoder(out).Encode(struct {
			Entries []jsonEntry    `json:"entries"`
			Counts  map[string]int `json:"counts"`
		}{Entries: rows, Counts: counts})
	}
	writer := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(writer, "WORKSPACE\tSTATUS\tFILES\tSESSIONS")
	for _, entry := range shown {
		fmt.Fprintf(writer, "%s\t%s\t%s\t%d\n", entry.key, sandboxStatus(entry.workspace.Phase),
			strings.ToLower(strings.TrimPrefix(entry.workspace.SaveState, "WORKSPACE_SAVE_STATE_")), len(entry.sessions))
	}
	if err := writer.Flush(); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "\nCurrent: %d  Running: %d  Sleeping: %d  Transitioning: %d  Need inspection: %d\nFiles saved: %d  Active tasks: %d\n",
		counts["current"], counts["running"], counts["sleeping"], counts["transitioning"], counts["needs_inspection"],
		counts["files_saved"], counts["active_tasks"])
	return err
}

func workspacePath(sessionID string) string {
	return "/api/sessions/" + url.PathEscape(sessionID) + "/workspace"
}

func sandbox(ctx context.Context, args []string, api platform.API, in io.Reader, out, errOut io.Writer) error {
	usage := errors.New("usage: polyagent sandbox list|show|pause|resume|release|operation|policy")
	if len(args) == 0 {
		return usage
	}
	switch args[0] {
	case "list":
		return sandboxList(ctx, args[1:], api, out, errOut)
	case "show":
		if len(args) != 2 {
			return errors.New("usage: polyagent sandbox show <session-id>")
		}
		return requestJSON(ctx, api, http.MethodGet, workspacePath(args[1]), nil, out)
	case "pause", "resume", "release":
		return sandboxAction(ctx, args[0], args[1:], api, in, out, errOut)
	case "operation":
		if len(args) != 3 {
			return errors.New("usage: polyagent sandbox operation <session-id> <operation-id>")
		}
		return requestJSON(ctx, api, http.MethodGet, workspacePath(args[1])+"/operations/"+url.PathEscape(args[2]), nil, out)
	case "policy":
		return sandboxPolicy(ctx, args[1:], api, in, out, errOut)
	default:
		return usage
	}
}

type sandboxOperationResponse struct {
	Operation struct {
		ID    string `json:"operation_id"`
		State string `json:"state"`
	} `json:"operation"`
}

func sandboxAction(ctx context.Context, action string, args []string, api platform.API, in io.Reader, out, errOut io.Writer) error {
	flags := flag.NewFlagSet("sandbox "+action, flag.ContinueOnError)
	flags.SetOutput(errOut)
	wait := flags.Bool("wait", false, "wait for the operation to finish")
	timeout := flags.Duration("timeout", 4*time.Minute, "timeout when waiting for completion")
	args, yes := extractYes(args)
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 1 || *timeout <= 0 {
		return fmt.Errorf("usage: polyagent sandbox %s [--wait] [--timeout <duration>] [--yes] <session-id>", action)
	}
	session := flags.Arg(0)
	if action == "release" {
		if err := confirm("Save workspace files and release sandbox for "+session, yes, in, errOut); err != nil {
			return err
		}
	}
	path := workspacePath(session)
	raw, err := api.JSON(ctx, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	var status struct {
		Workspace sandboxWorkspace `json:"workspace"`
	}
	if err := json.Unmarshal(raw, &status); err != nil {
		return err
	}
	if status.Workspace.Generation == "" || status.Workspace.Generation == "0" {
		return errors.New("workspace has no sandbox generation")
	}
	raw, err = api.JSON(ctx, http.MethodPost, path+"/actions", map[string]string{
		"action": action, "generation": status.Workspace.Generation, "request_id": rand.Text(),
	})
	if err != nil {
		return err
	}
	if !*wait {
		return printJSON(raw, out)
	}
	var accepted sandboxOperationResponse
	if err := json.Unmarshal(raw, &accepted); err != nil {
		return err
	}
	if accepted.Operation.ID == "" {
		return errors.New("sandbox action response is missing operation_id")
	}
	fmt.Fprintln(errOut, "Operation:", accepted.Operation.ID)
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	operationPath := path + "/operations/" + url.PathEscape(accepted.Operation.ID)
	for {
		raw, err := api.JSON(ctx, http.MethodGet, operationPath, nil)
		if err != nil {
			return fmt.Errorf("checking operation %s: %w", accepted.Operation.ID, err)
		}
		var result sandboxOperationResponse
		if err := json.Unmarshal(raw, &result); err != nil {
			return err
		}
		switch result.Operation.State {
		case "WORKSPACE_OPERATION_STATE_SUCCEEDED":
			return printJSON(raw, out)
		case "WORKSPACE_OPERATION_STATE_FAILED":
			if err := printJSON(raw, out); err != nil {
				return err
			}
			return fmt.Errorf("sandbox operation %s failed", accepted.Operation.ID)
		case "WORKSPACE_OPERATION_STATE_PENDING", "WORKSPACE_OPERATION_STATE_RUNNING":
		default:
			return fmt.Errorf("operation %s has an unknown state", accepted.Operation.ID)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for operation %s: %w", accepted.Operation.ID, ctx.Err())
		case <-time.After(time.Second):
		}
	}
}

func sandboxPolicy(ctx context.Context, args []string, api platform.API, in io.Reader, out, errOut io.Writer) error {
	usage := errors.New("usage: polyagent sandbox policy show | set --expected-revision <revision> --file <path|->")
	if len(args) == 1 && args[0] == "show" {
		return requestJSON(ctx, api, http.MethodGet, sandboxPolicyPath, nil, out)
	}
	if len(args) == 0 || args[0] != "set" {
		return usage
	}
	flags := flag.NewFlagSet("sandbox policy set", flag.ContinueOnError)
	flags.SetOutput(errOut)
	revision := flags.Int64("expected-revision", 0, "revision read from sandbox policy show")
	path := flags.String("file", "", "policy JSON object; use - for stdin")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return usage
	}
	if *path == "" || *revision <= 0 {
		return usage
	}
	if *path != "-" {
		file, err := os.Open(*path)
		if err != nil {
			return err
		}
		defer file.Close()
		in = file
	}
	data, err := io.ReadAll(io.LimitReader(in, (1<<16)+1))
	if err != nil {
		return err
	}
	var policy map[string]json.RawMessage
	if len(data) > 1<<16 || json.Unmarshal(data, &policy) != nil || len(policy) == 0 {
		return errors.New("expected a nonempty policy JSON object of at most 64 KiB")
	}
	for _, field := range []string{"idle_pause_enabled", "idle_timeout_seconds", "sleep_retention_seconds"} {
		if _, ok := policy[field]; !ok {
			return fmt.Errorf("policy must include %s", field)
		}
	}
	return writeSandboxPolicy(ctx, api, strconv.FormatInt(*revision, 10), policy, out)
}

func writeSandboxPolicy(ctx context.Context, api platform.API, revision string, policy map[string]json.RawMessage, out io.Writer) error {
	return requestJSON(ctx, api, http.MethodPut, sandboxPolicyPath, map[string]any{
		"policy": policy, "expected_revision": revision, "request_id": rand.Text(),
	}, out)
}
