# PolyAgent CLI

A Go command-line client for [PolyAgent](https://managed-agents.colab.duke.edu/). It signs in as a user and manages that user's agent templates, sessions, and integration API keys.

## Install

Install with Go 1.25 or newer:

```sh
go install github.com/Duke-ECE/managed-agents-cli/cmd/polyagent@v0.2.0
polyagent help
```

Prebuilt macOS, Linux, and Windows binaries are available on the [Releases page](https://github.com/Duke-ECE/managed-agents-cli/releases). Earlier releases use the `managed-agents` command. Verify the archive against `SHA256SUMS` before installing it.

During development, use `go run ./cmd/polyagent <command>` from this repository.

Existing scripts can keep using `managed-agents` via the legacy
`cmd/managed-agents` entry point. Both commands share the same sign-in session.

## Sign in

```sh
polyagent login
polyagent whoami
```

`login` opens GitHub OAuth in your browser. The CLI listens on `http://localhost:5173` for the one-time Supabase PKCE callback; that exact URL is already allow-listed for the platform. Close any Vite preview or other process using port 5173 before logging in. The callback page tries to close itself after authorization; if the browser blocks this, close the tab manually. The CLI exchanges the code for a user session and saves it in a hidden directory under your home folder. The browser does not hand its existing console session to the CLI; it performs a separate sign-in.

For an account with an email password:

```sh
polyagent login --email you@example.com
```

The password is read without echo on an interactive terminal and is not stored. The access and refresh tokens are stored in `~/.managed-agents/session.json` (`~` means the OS user home directory). On macOS and Linux, the CLI creates the directory with mode `0700` and the file with mode `0600`; Windows uses the user profile ACL. `logout` revokes the current CLI refresh token when possible and removes the file. It does not sign out browser sessions. After upgrading from an older Keychain or config-directory build, run `managed-agents login` once to create the new file-based session.

## Commands

```sh
polyagent whoami
polyagent account email new@example.com
polyagent account password

polyagent agents list
polyagent agents show <agent-id>
polyagent agents create --file agent.json
polyagent agents clone <agent-id>
polyagent agents archive <agent-id>

polyagent sessions list
polyagent sessions create --agent <agent-id> [--workspace <workspace-id>] [--permission read-only|workspace-write]
polyagent sessions info <session-id>
polyagent sessions show <session-id>
polyagent sessions permission <session-id> read-only|workspace-write
polyagent sessions rename <session-id> "New title"
polyagent sessions regenerate-title <session-id>
polyagent sessions regenerate-titles [--limit N] [--apply]
polyagent sessions end <session-id>
polyagent sessions delete <session-id>

polyagent keys list
polyagent keys create "server integration"
polyagent keys revoke <key-id>

polyagent chat --agent <agent-id> [--permission read-only|workspace-write] "Hello"
polyagent chat --session <session-id> "Continue"
polyagent logout
```

The built-in Default assistant has agent ID `a0000000-0000-0000-0000-000000000001`. Using the platform LLM requires membership. Agent templates are immutable after creation: clone one to make a new private template, and archive your old template. Platform templates are read-only but cloneable. Create input uses the backend JSON shape, for example:

```json
{
  "name": "Support assistant",
  "description": "Answers support questions",
  "system_prompt": "Answer clearly and concisely.",
  "llm_mode": "platform_default",
  "tools": []
}
```

For a custom model, supply `llm_mode: "custom"`, `llm_api_key`, `llm_base_url`, and `llm_model`. `llm_api_key` is write-only in the backend. Use `--file -` to read the create JSON from stdin when you do not want the provider key in a file.

Archive, end, delete, and revoke ask for confirmation; pass `--yes` in scripts. `sessions delete` permanently purges the transcript. Session list and transcript commands currently show the first/latest 50 records; pagination will be added after the initial CLI release.

Each session has a file-access preset. `workspace-write` is the default and
keeps the read, write, edit, and bash tools. `read-only` exposes inspection
only: file changes and shell commands are unavailable. `sessions create
--permission` chooses the preset for a new session, and `chat --permission`
does the same when it creates a session from `--agent`; passing `--permission`
with `--session` is rejected. `sessions permission <id> <mode>` switches an
active session. The choice is persisted on the session, shown as the
`PERMISSION` column by `sessions list`, and returned by `sessions info`.
Switching is rejected while a turn is running or after the session has ended.
`sessions show` remains the transcript command; `sessions info` returns the
session record including its permission preset.

`sessions regenerate-title <id>` regenerates the title of one owned session
through `POST /api/sessions/:id/title/regenerate` and prints the returned
title. `sessions regenerate-titles` is the separate owner-only batch command.
It scans the signed-in owner's active and ended sessions through
`/api/sessions` offset pagination and selects at most `--limit N` sessions
(1–10, default 1) whose trimmed, case-folded title is missing, blank,
`New chat`, `Untitled`, or `未命名`. Other titles are never selected. By
default it is a dry run that prints JSON with the candidate IDs, current
titles, and candidate count without calling the regenerate endpoint. With
`--apply`, it re-reads each selected session, skips sessions whose title is
no longer eligible (for example, a chat renamed before applying), and
regenerates the remaining eligible sessions sequentially. The JSON summary
reports applied titles and skipped sessions. Apply stops at the first API or
provider failure, preserves the summary of earlier successes, and never
retries a regenerate POST automatically.

`keys create` prints the new API key secret once. Save it in the third-party application's secret manager; the CLI does not retain it. Integration API keys authenticate only `/api/sessions*`, while user login is required for account, agent, and key management. Do not put either key into client-side browser code.

The `chat` command streams text and prints the session ID to stderr so you can continue it. If the stream ends before a `done` event, inspect `sessions show <id>` before resending: the currently deployed API does not deduplicate chat submissions.

## Workspaces and sandboxes

These commands use the workspace lifecycle endpoints enabled by the local
Alibaba Compose profile. Use the same account and API endpoint as the web
console.

```sh
polyagent workspaces list --json
polyagent sessions create --agent "$agent_id" --workspace "$workspace_id"
polyagent chat --events --session "$session_id" "Read the workspace marker"
polyagent sandbox show "$session_id"
polyagent sandbox pause --wait "$session_id"
polyagent sandbox resume --wait "$session_id"
polyagent sandbox release --wait --yes "$session_id"
polyagent sessions end "$session_id" --yes
```

Omit `--workspace` to use the deployment's default binding for a new session.
You can also pass `--workspace` directly to `chat --agent`. An existing session
keeps its original workspace. The create command returns the session ID as
JSON so scripts can record the binding before sending a turn.

`chat --events` emits newline-delimited JSON. The initial `session` event
contains the session ID, followed by streamed events including `text_delta`,
`tool_call`, `tool_result`, and `done`. Tool event payloads can contain
workspace data. The process exits with an error when a turn fails or ends
without `done`. When asserting saved history in local integration tests,
poll `sessions show` briefly after `done` because the runtime writes the
transcript asynchronously.

Sandbox actions use the current workspace generation and return an operation
ID. `--wait` polls until success or failure, with a default timeout of four
minutes. Check an accepted operation with
`polyagent sandbox operation <session-id> <operation-id>`.
`release` requests save and release for the shared workspace's compute.

Every signed-in account, including administrators, has the same sandbox
commands. There is no deployment-wide CLI inventory or deployment policy
editing; Projects remains the project directory and Sandbox is owner-scoped.

```sh
polyagent sandbox list [--status current|running|sleeping|transitioning|needs-inspection] [--json]
polyagent sandbox policy show
polyagent sandbox policy set --expected-revision "$revision" --file policy.json
```

`sandbox list` reads the owner-scoped `/api/sandboxes/usage` endpoint and shows
current sandboxes by default. `--status` filters running, sleeping,
transitioning, or needs-inspection entries; released or absent workspaces are
not part of this view (use `workspaces list` for the project directory). JSON
includes the owner-facing workspace entries, linked session details, and usage
counts `current`, `running`, `sleeping`, `transitioning`, `needs_inspection`,
`files_saved`, and `active_tasks`. The command does not call deployment-wide
administrator routes.

For a user policy update, use the `current.revision` from
`sandbox policy show` and pass a JSON object containing
`idle_pause_enabled`, `idle_timeout_seconds`, and `sleep_retention_seconds`.
The server validates the revision, values, and deployment bounds, and applies
the saved revision to newly created sandboxes. Deployment capacity, provider
lease, archive timeout, and other deployment-owned fields are not editable
from the CLI.

## Development

```sh
GOTOOLCHAIN=local go build ./...
GOTOOLCHAIN=local go vet ./...
GOTOOLCHAIN=local go test ./...
```

Public service settings default to production and can be overridden for a staging environment with `MANAGED_AGENTS_API_URL`, `MANAGED_AGENTS_SUPABASE_URL`, and `MANAGED_AGENTS_SUPABASE_ANON_KEY`. The built-in anon key is public and used only to call Supabase Auth; no service-role key is part of this CLI.

Set `MANAGED_AGENTS_API_URL=http://localhost:5173` for local Compose and
supply the staging Supabase URL and anon key. Set
`MANAGED_AGENTS_SESSION_FILE` to a separate private path before signing in to
isolate testing credentials. Unset it to use the default user session file.
Email/password login works while Compose is using the browser OAuth callback
port.

The source of truth for the CLI's scope and release status is [requirement 0003](https://github.com/Duke-ECE/managed-agents-design/tree/feat/third-party-chat-sdk/requirements/0003-managed-agents-cli).
