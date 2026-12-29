# managed-agents-cli

Go 1.25 command-line client for PolyAgent. Follow the workspace instructions and [Duke-ECE standards](https://github.com/Duke-ECE/standards/blob/main/AGENTS.md), applying service-only rules only to server repositories.

- Command entry points: `cmd/polyagent` and the legacy `cmd/managed-agents`. Both use `internal/cli/`; Supabase Auth, credentials, and backend HTTP client: `internal/platform/`.
- Browser login uses PKCE with the exact, already allow-listed `http://localhost:5173` callback. Never print authorization codes, access or refresh tokens, passwords, or API keys except the one-time result of `keys create`.
- User sessions default to `~/.managed-agents/session.json` under the OS user home directory. Use `MANAGED_AGENTS_SESSION_FILE` to isolate a staging session. On Unix, the file is mode 0600 and its directory is created mode 0700; Windows relies on the user profile ACL. Keep the service-role key out of this repository and binary.
- Use user JWTs for `/api/me`, `/api/agents`, `/api/keys`, and `/api/sessions*`. Platform API keys authenticate only `/api/sessions*` in third-party applications.
- Sandbox commands are owner-scoped. `sandbox list` derives the signed-in user's current sandboxes from session/workspace APIs (or an eventual owner inventory endpoint); `sandbox policy` uses `/api/sandboxes/policy`. Never add deployment-wide administrator inventory or policy commands: the admin role only manages accounts and platform LLM providers.
- Agent templates are immutable after creation. Use clone and archive; never add an update command that calls the backend's rejecting PATCH route.
- Run `GOTOOLCHAIN=local go build ./...`, `go vet ./...`, and `go test ./...` before committing. Use stdlib `testing` and fake HTTP servers. All code comments and docs are English.
