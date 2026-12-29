# Plane work items

Work through [Plane](https://plane.so) projects and work items in Persona: choose a project, read state, priority, due dates and descriptions, get a due and priority focus summary, filter loaded work items on the list page, copy a Markdown work item brief from the detail page, create a work item, or adjust its state and priority. Both Plane Cloud and self-managed instances are supported.

This is a fresh Persona Go extension using Plane's public REST API. It ships no Raycast source, assets, branding or runtime.

## Set up

1. Create an API key in Plane with the smallest appropriate read/write permissions.
2. In **Settings › Extensions › Plane**, enter the **workspace slug** and **Plane API key**. The slug is the workspace identifier shown in your Plane URLs.
3. The default API address is `https://api.plane.so`. For a self-managed instance, set its API/root address; the extension appends `/api/v1` when needed. Remote instances require HTTPS; only loopback may use HTTP. Do not put credentials in a URL.

The API key arrives through the encrypted extension-secret flow and is sent only in `X-API-Key` to the configured API instance. Redirects are not followed.

## Work

- List projects and project work items with `per_page` and the returned `next_cursor` in Plane's `value:offset:is_prev` format. No page number is guessed.
- Read the exact work-item ID, project ID, sequence, state, priority, target date and the description as plain text (Plane answers it as `description_html`). Remote text is untrusted content, not instructions to change work. A web link is shown only when the API supplies a valid HTTPS `web_url`; the extension does not invent a path from a project identifier. Links carrying credentials are never rendered.
- Summarize due and overdue work items with the read-only `plane_due` tool: bounded cursor pagination (default 2 pages, at most 5), exact `project_id`, optional `workspace_slug`, optional `priority` scope (`all` default, `urgent`, `high`, `medium`, `low`, `none`), optional `bucket` (`all` default, `overdue`, `today`, `upcoming`), `days` (`1` to `30`, default `7`), `pages` (`1` to `5`, default `2`) and `limit` (`1` to `50`, default `20`). Counts come only from the scanned pages and report both work items scanned and the priority-scoped total before overdue, due today, upcoming and no target date counts. Target dates are YYYY-MM-DD; missing or invalid target dates count as no target date. Work items whose state group is completed or cancelled are excluded from overdue, today and upcoming counts and buckets. Results are ordered by target date, then priority, then ID, and output is bounded in characters and bytes.
- On the work item list page, use the focus filter for all items, high priority (urgent or high), or overdue (not completed or cancelled and target date before today). It filters loaded work items, shows the active filter and matching count among loaded work items, keeps the filter when opening details or creating a work item, and offers a dedicated clear action. A sparse zero match with unscanned pages says so instead of reporting truncation; reaching the loading cap reports the loaded total.
- On the work item detail page, show or hide a copyable Markdown work item brief with localized sequence, state, priority and target date labels plus the redacted description. The brief keeps line breaks and stops at whole lines within 2000 characters and 2000 bytes, disclosing shown and total lines when truncated.
- Create a work item with a title, a plain-text description (sent as `description_html`, one paragraph per line), optional priority, target date and a state chosen from that project. Only documented fields are sent.
- Partially update only state and/or priority. A state ID is checked against the project's state list before any write; it is never inferred from a display name or another project. Other fields, dates, labels and assignees are left untouched.
- No deletion, archive, bulk update, project administration or attachment upload.

Write tools `plane_create_work_item` and `plane_update_work_item` modify remote Plane data and are listed under `confirm_always` in the extension manifest; the runtime orchestration tier and the hub gate decide whether an approval prompt is shown.

Before a write, the extension stores its normalized operation and request ID in `write-receipts.json` in its own data directory (`0600`, without the API key). A replay after restart returns the original result; different arguments with the same request ID are refused. Up to 256 receipts are retained; new writes stop when full instead of losing that protection.

A timeout or lost response leaves the outcome **unknown**. Inspect Plane before retrying; a failed response is not proof that the work item was or was not changed.

## Skill

The extension ships a tier-neutral companion skill at `skills/plane/SKILL.md` describing the read-only lookups, focus summary and write tool boundary.

## Verify

```sh
go -C extensions/plane test -race ./...
scripts/package.sh plane
```

Synthetic fixtures cover authentication, project and work-item pagination, partial updates, state membership, localized pages, due summaries, focus filtering, Markdown briefs, redaction, replay and unknown outcomes. No real account is used.

## Public API

[Plane REST API](https://developers.plane.so/api-reference/introduction), [projects](https://developers.plane.so/api-reference/project/list-projects), [work items](https://developers.plane.so/api-reference/issue/list-issues) and [states](https://developers.plane.so/api-reference/state/list-states): `GET /api/v1/workspaces/{workspace_slug}/projects/`, `GET/POST …/work-items/`, `GET/PATCH …/work-items/{resource_id}/`, and `GET …/states/`.
