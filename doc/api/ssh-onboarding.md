# SSH onboarding from AI chat

An administrator asks the AI to automatically onboard a new Linux host. The
`request_ssh_onboarding` tool creates a user-owned intent and interrupts the turn
with a `form_select` payload: `{"kind":"ssh_onboard","job_id":"..."}`.
The card submits credentials directly to the center. The model never receives
passwords, private keys, passphrases, installer source or remote command output.
API and subscription-backed LLMs use the same tool and execution service.

## API

All endpoints under `/api/n9e/ssh-onboarding` require authenticated administrator
access. Job reads and mutations also require the creating user's identity.
They return Nightingale's standard `dat` / `err` envelope and `Cache-Control:
no-store`. This endpoint family is excluded from request/response body logging.
Use HTTPS except on a local development instance.

- `GET /meta`: suggested reporting URL and metric datasource IDs.
- `GET /:id`: safe snapshot, including phase, host fingerprint and observed signals.
- `POST /:id/probe`: `{host, port}`. Obtains the host key without sending credentials.
- `POST /:id/start`: `{fingerprint, username, password?, private_key?, passphrase?,
  server_url, datasource_id, group_id?}`. The operator verifies the fingerprint
  before starting. Supply exactly one authentication method. The host and port
  are taken from the probed intent, not from the start request. The authenticated
  connection must present the same fingerprint. Start consumes the intent once.
- `DELETE /:id`: cancels connection/waiting; does not uninstall remote changes.

The backend runs only the shipped Categraf installer via SSH stdin, as root or
with `sudo -n`. Arbitrary commands are not accepted. Credentials exist in memory
only during execution. Agent API credentials, if configured, are inserted into
the remote config, mode 0600, and sent only to the reporting endpoint explicitly
approved by the operator. That endpoint must be the actual Nightingale service,
reachable from the remote host (not a development frontend or localhost URL).

## Execution and verification

Supported: new Linux amd64/arm64 hosts, password or private key (including an
encrypted key), root or passwordless sudo. Uses the server-pinned official
Categraf GitHub release. If the server has an operator-staged package in its
configured agents directory (`categraf-linux-amd64.tar.gz` or
`categraf-linux-arm64.tar.gz`), it transfers that package over the pinned SSH
connection into a private temporary directory and checks SHA256 before use.
Operators must verify staged packages against the official release checksums.
Without a matching staged package, the target needs outbound access to GitHub
downloads. Upload files are removed after execution; a broken connection may
leave a private temporary upload directory on the target.
No overwrite of `/opt/categraf`, no automatic firewall changes and no arbitrary
AI shell. A generated `n9e-<uuid>` identity prevents collisions with existing
hosts. An optional business group is assigned after verification.

Phases: pending → probing → ready → connecting → installing → verifying →
succeeded / failed / cancelled. `succeeded` requires a newly registered target,
fresh heartbeat and observable Prometheus metrics. Installation exit status
alone is insufficient. Verification lasts up to 3 minutes; the whole job has
a 12 minute deadline. Timeout or cancellation may leave a partially installed
collector: inspect the remote host before retrying.

Jobs are held in memory for 24 hours, capped at 1000, with at most 8 concurrent
executions and one active execution per SSH address. A center restart expires
cards; it cannot recover in-flight execution. Multiple center replicas require
session affinity. Shared chat views cannot submit or poll this form. Reloading
an owned chat restores status without resubmitting installation.

## Codex subscription runtime

The runtime waits for its Nightingale MCP catalog and allows discovery of deferred
tools. Only `request_ssh_onboarding` (opens the form) and
`get_ssh_onboarding_status` (reads status) have explicit noninteractive MCP approval.
SSH execution is not exposed as a model tool: `/start` still requires the operator's
form submission, ownership, admin rights, and the approved host fingerprint.
The Codex shell sandbox remains read-only. Configuration keys follow the
[official Codex configuration reference](https://developers.openai.com/codex/config-reference/).
