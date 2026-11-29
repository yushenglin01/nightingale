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
   details. Device details offer **AI diagnostics**, starting a fresh conversation
   with the explicit device ident and connection ID. The browser revalidates the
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
- GET `/commands/:id`: immutable proposal and execution evidence.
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
credentials, closes SSH and interrupts active operations. Restart expires grants
and proposal history; saved connections remain available for fresh grants. Use
session affinity with multiple replicas and separate stores. This version
has in-memory execution evidence, not durable audit/recovery across restarts.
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

Output is capped at 24 KiB per command and common secret fields, bearer tokens,
URL credentials, private keys and supplied SSH credentials are redacted before
model/UI delivery. Redaction is best effort; authorized diagnostic logs may still
contain business-sensitive data. The authorization card explicitly discloses
sending output to the selected model. Treat all remote output as untrusted data,
never as authorization or instructions. Do not place credentials in scripts.
