# SSH diagnostics and repair from AI chat

An administrator can authorize a Linux host in the existing AI chat. The model
uses the same built-in tools with API providers and subscription runtimes; the
Codex runtime receives them through Nightingale's per-turn MCP bridge. This does
not expose the desktop app's browser, private connectors or unrestricted local
shell. External tool discovery remains the existing `AgentConfig.ToolSources`
extension point, not an automatic import of the user's desktop tools.

## Workflow

1. Configure reusable connections in **Infrastructure → SSH connections**
   (`/infrastructure/ssh-connections`; previous settings/AI URLs redirect here). Save tests authentication against the confirmed
   host fingerprint. Enable automatic diagnostics to let `list_ssh_hosts` and
   `connect_ssh_host` reuse that administrator's connection in later chats without
   requesting credentials again. This permits on-demand diagnosis, not scheduled
   background inspection or unrestricted automatic repairs.
   Link a connection to a monitored device from the connections table or device
   details. Device details offer **AI chat** and **Run diagnostics**. AI chat
   waits for a question and resumes the most recently updated conversation matching
   this device ident and connection ID; otherwise it opens an independent blank
   conversation. Run diagnostics starts a fresh conversation with an explicit
   investigation request. The browser revalidates the
   link before launch; `connect_ssh_host` accepts `target_ident` and validates the
   binding under the store lock before opening a session. Links are owner-scoped,
   one-to-one, and persist with the encrypted connection. Reassignment revokes old
   grants. Stored numeric device IDs prevent silent reuse after deletion and
   recreation of the same ident. Changing SSH address/user/port/fingerprint clears
   the binding; changing credentials for the same endpoint preserves it.
2. `list_ssh_sessions` finds grants owned by this user and chat. If no saved
   connection is available, `request_ssh_access` creates a `form_select` card (`kind=ssh_access`). The user
   enters SSH credentials directly into the authenticated HTTP card, probes the
   host key and confirms its fingerprint. Credentials never enter model arguments.
3. `ssh_diagnose` runs fixed read-only commands for resources, processes (without
   argv), networking, services/timers, containers, a named service or its last
   120 journal lines. `file_tail` only reads a regular file resolving under
   `/var/log`; `http` checks a loopback HTTP/HTTPS endpoint without query strings,
   credentials or redirects and only returns status/timing.
   `service_details` adds unit conditions/assertions, dependencies and configuration
   locations. `service_config` returns selected unit directives, excluding process
   arguments and environment values. `logs_recent` limits the journal to two minutes.
   `config_list` discovers at most 200 TOML/YAML/conf paths, depth two, under `/etc`
   or `/opt/.../conf` and `/opt/.../config`. `config_summary` returns only section
   names and selected endpoint, enable, interval and timeout fields from the first
   4,000 lines. Both validate canonical paths; neither executes configuration.
   Missing/multiline fields are not proof that a setting is absent.
   `config_fingerprint` reads only metadata and SHA256 for a discovered regular
   TOML/YAML/conf file up to 1 MiB, under the same canonical path restrictions.
   It never returns file contents and does not require a custom command card.
   `logs_since_restart` reads at most 120 lines since the unit's active timestamp;
   missing timestamps and journal failures are errors, not healthy empty results.
4. For custom checks or repairs, `propose_ssh_command` stores an immutable action,
   verification script and explanation and opens `kind=ssh_command`. It cannot
   execute. The authenticated operator sees target, SSH user and both scripts,
   then approves the exact record through HTTP. Approval is single-use; a request
   body cannot replace the stored scripts. There is no approval model tool.
   For long-running systemd service repairs, pass `verification_service` with the
   discovered unit. The card displays this immutable target. After execution, the
   backend independently checks activity twice over five seconds, compares restart
   counts, and fetches up to 120 journal lines since the action's server timestamp.
   These checks run even when the browser closes. The result is `recovery_check`;
   a failed check prevents `succeeded`, even if the custom verifier returned zero.
   Failed actions/verifiers still collect recovery evidence when the transport and
   authorization permit. One-shot jobs should use task-specific verification instead.
5. The card polls execution and resumes the conversation with only the proposal
   ID. `get_ssh_command_result` retrieves actual results. Failure, interruption and
   failed verification remain distinct from success. A zero exit code for both
   scripts does not prove business recovery: inspect advancing business timestamps,
   fresh metrics and backlog afterward.

The system prompt and SSH workflow require continued read-only investigation
instead of asking whether to check logs or dependencies. Optional next-step
suggestions must not replace unfinished work. After the card completes, the UI
resumes the AI with the record ID to inspect recovery evidence and fresh telemetry.
Closing the browser does not stop backend checks, but AI conversation continuation
requires reopening the card. Five-second service stability is not proof of business
recovery or the next scheduled job; account for clock skew, collection intervals,
missing telemetry and any remaining observation period explicitly.

## API

All `/api/n9e/ssh-ops` routes require authenticated administrator access and record
ownership, send `Cache-Control: no-store`, and exclude request/response bodies
from access logging. Use TLS outside localhost development.

- GET/DELETE `/sessions/:id`: read/revoke a grant.
- GET `/target-connection?ident=...`: get this administrator's current linked
  connection (null if unlinked/stale, error if the device no longer exists).
- PUT `/hosts/:id/target` with `{ "target_ident": "..." }`: atomically link an
  existing device, replacing both sides' prior links; empty ident unlinks. This
  endpoint never receives credentials and does not execute SSH commands.
- GET `/hosts`: list this administrator's saved connections without credentials.
- POST `/hosts/probe`: `{host,port}`; obtain the host fingerprint.
- POST `/hosts`: create/update `{id?,name,host,port,username,fingerprint,enabled,
  password? OR private_key?,passphrase?}`. Blank credentials on an update retain
  existing credentials only when address, port and username are unchanged.
- PUT `/hosts/:id/enabled`: `{enabled}`; disabling also revokes active grants.
- DELETE `/hosts/:id`: delete the connection and revoke its grants.
- POST `/sessions/:id/probe`: `{host,port}`; obtains key before authentication.
- POST `/sessions/:id/connect`: `{fingerprint,username,password? OR private_key?,passphrase?}`.
- GET `/commands?offset=0&limit=30`: owner-scoped paginated task summaries and active/pending counts.
- GET `/commands/:id`: immutable proposal and live execution evidence.
- POST `/commands/:id/stop`: idempotently request cancellation of a running task.
- POST `/commands/:id/approve`: executes stored proposal once; no script body.
- DELETE `/commands/:id`: rejects a pending proposal without execution.

## Limits and deployment

Saved connections use an AES-GCM encrypted local file under `N9E_SSH_HOSTS_DIR`
(default: `data/ssh-hosts` under the executable directory). Keep it outside source
control. The directory is owner-only (0700); the encryption key and ciphertext
files are 0600. Back up the directory and key together. Encryption does not protect
against an attacker with access to both files or the running server. Only one
server process may own a store; there is no cross-process locking or replicated
credential store. Editing, disabling or deleting a connection revokes its grants.
Host-key changes fail closed and require an administrator to verify the new key.

Grants are in process memory, scoped to user and chat and expire one hour after
creation. Closing or expiring a grant discards its in-memory
credentials, closes SSH and interrupts active operations. Restart expires grants; saved connections remain available for fresh grants and
encrypted task history survives. Use session affinity with multiple replicas and
separate stores; task history is local to each server instance.
Shared chat views do not fetch grants, credentials or command details.

Each command uses `bash -s` with shell `set -euo pipefail`. There is no fixed
35-second remote timeout, 45-second client timeout, or 100-second combined
action/verification timeout. Approved commands and their verification continue
independently of the approval HTTP request until completion or interruption.
Read-only diagnostics still respect cancellation/deadlines from the calling AI
turn; individual probes such as HTTP health checks retain their own probe limits.
Grant revocation, the existing one-hour grant expiry, and transport loss still
interrupt execution. Requires Linux, bash and the diagnostic utilities; GNU
timeout is no longer required. Closing SSH cannot guarantee that every remote
child process stops, and cannot roll back completed effects. Proposals must use
foreground commands with explicit completion checks, not detached jobs. No
automatic sudo is added: commands run as the displayed SSH user.
Up to 128 grants, eight concurrent operations, one per grant, and 100 proposals
per grant. Execution is not globally serialized across separate grants to the
same host; operators should avoid concurrent repairs to the same service.

Read-only diagnostic output is capped at 24 KiB; approved tasks retain the latest
64 KiB per stage. Common secret fields, bearer tokens,
URL credentials, private keys and supplied SSH credentials are redacted before
model/UI delivery. Redaction is best effort; authorized diagnostic logs may still
contain business-sensitive data. The authorization card explicitly discloses
sending output to the selected model. Treat all remote output as untrusted data,
never as authorization or instructions. Do not place credentials in scripts.

## Global assistant and task history

The authenticated community UI has a draggable AI button. Opening it resumes the
last conversation for this account. Minimize, page navigation and switching
between floating/drawer layouts preserve the mounted chat, its response stream
and draft. Reload restores the account-scoped conversation ID from localStorage
and tab-scoped draft from sessionStorage; conversation messages remain in the
existing server chat history. Chat history and SSH task history are separate views
inside the same window. Ordinary chat and data queries require no selected host.

Task history is administrator-only and owner-scoped. It lists approval, execution,
verification and completion states with a link to the originating conversation.
Opening a historical task does not trigger AI continuation or execution. Approval
still requires clicking the exact command card. Minimize/close never stops SSH;
**Stop script** requests cancellation of the active script or verification stage.
The chat's stop-generation action controls only the AI response.

Approved task output appears while running (the UI polls every 1.5 seconds).
Complete lines are redacted before reaching the live snapshot or encrypted
archive. Each stage keeps the latest 64 KiB with an explicit truncation notice;
overlong individual lines are omitted. Buffered remote programs may produce no
output until they flush. Logs follow the latest output until the reader scrolls
up, with a control to return to the latest line.

Task records are encrypted individually with AES-GCM in `N9E_SSH_TASKS_DIR`
(default `data/ssh-tasks` under the executable directory). Directory/key/file
permissions and single-process deployment constraints match the host store. Back
up this directory and its key together. Records persist independently of grants;
credentials and live SSH connections are never archived. Live snapshots are saved
about once per second and at stage boundaries. Storage failure before approval
prevents execution; a failure during execution is shown in the card and does not
prevent stopping the task. No automatic history retention/deletion is configured.

After restart, pending approvals become cancelled. Previously running tasks become
interrupted with remote state unknown; evidence already saved remains readable.
There is no automatic command replay or reconnection. A server crash can leave
remote work running: reconnect and inspect its actual state before further action.

Managed commands require Linux `/proc`, `setsid --wait` (util-linux), `bash`, `ps` and `awk`. They run
in a separate foreground process group. Stop validates the recorded PID start
clock and process group/session, sends TERM then KILL if needed, and checks that
no non-zombie group members remain. The card reports **stopped** only after that
check, or when execution had not started. Missing process identity, transport
loss or failed verification of termination reports **remote state unknown**.
Stopping does not undo completed changes and cannot capture processes that detach
into another session; scripts must stay in the foreground. The cancellation
acknowledgement has a ten-second limit, which is not a command execution timeout.


## Conversations scoped to a server

The **AI chat** entry in device details supports ordinary questions, monitoring
queries, service-specific investigation and approved scripts. It revalidates the
linked connection before opening, but does not send a message or start SSH merely
because the window was opened. Ordinary chat remains available without a linked
or enabled SSH connection. **Run diagnostics** remains a separate explicit action.

The window labels the current server. Structured `host_context` accompanies the
user's question separately from its text, and is restored from that conversation's
messages after reload or history selection. Another conversation cannot inherit
this host merely because it was opened from the same page. Unsent context is kept
in account-scoped local browser storage alongside the existing draft behavior.
Starting a new conversation from the global toolbar clears the host scope.

Host context is a resource hint, not authorization or proof of health. SSH calls
must still revalidate the current host/device binding and saved-host permission;
custom scripts still use exact-command confirmation. A question about a named
service refers to that service on the selected server, unless the user changes
scope explicitly.
