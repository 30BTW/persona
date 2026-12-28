# Hub Backup

Persona extension that runs scheduled and on-demand Persona Hub backups directly inside the extension (`execution_mode: "builtin"`), exposes live progress, snapshot status, recent backup snapshots, and redacted logs in Persona Web and Apps, and delivers deduplicated Inbox alerts on failure, off-site degradation, or staleness. It also supports `execution_mode: "external"` to monitor `scripts/operations/persona_backup.py` or standalone `systemd` backup setups.

It also provides read-only assistant tools through the `hubbackup` connector and a matching skill (`skills/hub-backup/SKILL.md`), so the owner can ask in chat whether Hub backups are healthy, when the last success happened, whether off-site sync failed, or which local snapshots exist:

- `hubbackup_status` (optional `include_problems` boolean, default `true`): reports execution mode, overall health (`healthy`, `stale`, `degraded`, `failed`, `unconfigured`), last run and last success in UTC with relative age, stale-threshold margin, database backup status, file snapshot status, off-site sync configuration and latest result, and redacted problems with remediation hints. Host paths, SSH hosts, usernames, ports, DSNs, and tokens are never returned.
- `hubbackup_snapshots` (optional `limit` integer 1-50, default `10`): lists real local snapshot directories newest first with sanitized basename ids, kind, creation time, bounded size, and latest/verified markers. Symlinks and non-directory entries are rejected, the scan is capped at 500 entries, and host paths are never returned.

The extension detail page renders a bounded read-only "Recent backup snapshots" section (at most 10 entries) alongside the existing status, storage, database, job, action, and redacted log sections. The page stays within the 300-component view limit, passes `wire.CheckView`, and works for older UI versions including `UIVersion == 1`.

## Execution modes

1. **Built-in mode (`execution_mode: "builtin"`, default)**:
   - Driven by Persona's built-in scheduler (`contributes.schedules`, default daily at `03:30` owner time, toggleable in extension settings) and the on-demand **Run backup now** button.
   - Reads `database_url` from `<persona_home>/hub.json`, dumps configured PostgreSQL databases (or auto-discovers the primary DB plus `persona_manager` when present) and cluster globals (`pg_dumpall --globals-only`), verifies each archive with `pg_restore --list`, and writes `SHA256SUMS`.
   - Snapshots `<persona_home>` via incremental `rsync -a --delete --link-dest` (excluding ephemeral caches/logs/sockets/staging dirs), verifies critical identity files landed, writes `RESTORE.md`, and applies daily/weekly retention pruning.
   - Optionally replicates both DB and file snapshots to an off-site SSH host (`remote_host`, `remote_dir`) with remote SHA-256 verification and matching retention pruning.
   - Uses an OS `flock` lockfile + atomic staging/promotion + atomic `status.json` updates. Note: because the built-in schedule runs inside `personad`, backups will not trigger while `personad` itself is down; cold recovery steps are written to `<backup_dir>/RESTORE.md`.
2. **External mode (`execution_mode: "external"`)**:
   - Reads an external `status.json` (`scripts/operations/persona_backup.py` or single-snapshot format) and optionally triggers a validated `systemd` user `.service` unit (`systemctl --user start --no-block`) on demand or via the schedule.

## Configuration

| Field | Default | Purpose |
| --- | --- | --- |
| `execution_mode` | `"builtin"` | `"builtin"` runs native backups inside the extension; `"external"` monitors an external `status.json` + optional `systemd_unit`. |
| `persona_home` | `"~/.persona"` | Hub data directory to back up (built-in mode). |
| `backup_dir` | `"~/backups/persona-hub"` | Local backup destination containing `db/`, `files/`, `status.json`, `backup.log`, and `RESTORE.md` (built-in mode; must not overlap `persona_home`). |
| `databases` | `""` | Optional comma-separated PostgreSQL DB names (built-in mode; empty auto-discovers primary DB + `persona_manager`). |
| `pg_bin_dir` | `""` | Optional directory containing `pg_dump` / `pg_dumpall` / `pg_restore` (empty searches `~/.local/share/persona-tools/pg*/bin`, `~/.local/bin`, and `PATH`). |
| `remote_host` | `""` | Optional SSH host or alias for off-site incremental replication (built-in mode; empty disables off-site sync). |
| `remote_dir` | `"backups/persona-hub"` | Relative directory under remote `$HOME` for off-site snapshots (built-in mode). |
| `keep_daily_db` | `14` | Daily DB snapshots retained locally and remotely (`1`–`365`). |
| `keep_weekly_db` | `4` | Weekly hardlinked DB snapshots retained (`0`–`52`, `0` disables). |
| `keep_daily_files` | `14` | Daily incremental file snapshots retained locally and remotely (`1`–`365`). |
| `status_file` | `"~/.local/state/persona-backup/status.json"` | Path to external backup `status.json` (external mode). |
| `log_file` | `""` | Optional external backup log path (external mode). |
| `systemd_unit` | `"persona-backup.service"` | Optional `.service` unit started via `systemctl --user start --no-block` (external mode; empty = read-only). |
| `stale_after_hours` | `36` | Hours since last successful backup before flagging stale and alerting. |
| `log_tail_lines` | `15` | Number of redacted trailing log lines shown in the detail page (`0` disables). |
| `alert_on_degraded` | `true` | Emit an Inbox alert when local backup succeeds but off-site replication fails. |
| `triage_rules` | `""` | Custom Inbox triage rules for backup alerts; leave empty to default all alerts to **Needs you** (`action`). |

## Sandbox note

Running built-in backups (reading `<persona_home>/hub.json`, running `pg_dump`/`rsync`/`ssh`, writing `<backup_dir>`) or reading host files / invoking `systemctl --user` in external mode requires disabling the extension sandbox for `hub-backup` in the Hub's extension settings.

## Local verification

```sh
go -C extensions/hub-backup test -race -count=1 ./...
bash scripts/extensions/package.sh hub-backup
python3 -I scripts/extensions/check-program-version.py hub-backup
python3 -I scripts/extensions/test-manifest.py
```
