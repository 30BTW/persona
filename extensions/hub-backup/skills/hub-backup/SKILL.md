---
name: hub-backup
description: Persona Hub backup health, off-site sync status, and recoverable local backup snapshots. Use when the user asks whether Persona Hub backups are healthy, when the last successful backup happened, whether off-site sync reported errors, or which backup snapshots exist.
---

# Hub Backup (hub-backup)

Use the read-only Hub Backup connector tools to answer questions about Persona Hub backups. Never trigger a backup, restore, overwrite, delete, or SSH command from this skill, and never promise to run one.

## Tools

1. **Backup health** - call `hubbackup_status` when the user asks whether backups are normal, when the last success was, how close the backup is to the stale threshold, or whether off-site sync failed. It returns execution mode, overall health (healthy / stale / degraded / failed / unconfigured), last run and last success time in UTC with relative age, stale-threshold margin, database backup status, file snapshot status, off-site sync configuration and latest result, and redacted problems with fix hints. Pass `{"include_problems": false}` only when the user asks for a short status without problems.
2. **Recent snapshots** - call `hubbackup_snapshots` when the user asks which backups exist or what can be restored. It lists real local snapshot entries newest first with sanitized basename ids, kind, creation time, bounded size, latest and verification markers. Pass `{"limit": 10}` by default; allowed values are integers 1 through 50.

## How to answer

- Lead with the conclusion in one sentence (healthy, stale, degraded, failed, or not configured), then list only the relevant facts and next steps.
- Reply in the user's language. Use the UTC ISO times from the tool together with the relative age it provides.
- If a tool returns a gentle notice (not configured, sandbox restricted, no snapshots yet, unreadable directory), relay it plainly and suggest checking the Hub Backup extension settings. Do not guess paths or invent snapshots.
- Never print or ask for host absolute paths, Windows paths, SSH hosts, IP addresses, usernames, ports, passwords, tokens, or database DSNs. The tools already redact them; keep them redacted.
- Never start or offer a restore, overwrite, or deletion. If the user wants to recover, point them to the RESTORE.md guide in the backup directory and let them decide and confirm the steps on the host.
