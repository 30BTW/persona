# Nextcloud personal files and safe Markdown notes

Search your self-hosted [Nextcloud](https://nextcloud.com) personal files in Persona, inspect metadata, read bounded text/Markdown content, and create a new Markdown note without overwriting an existing file.

This is a fresh native Persona Go extension built from Nextcloud's official WebDAV documentation. It contains no Raycast source, assets, branding or runtime.

## Set up

1. Create an app password in Nextcloud's personal security settings. Do not use the ordinary account password.
2. In **Settings › Extensions › Nextcloud**, enter the instance URL, username and app password. For example `https://cloud.example.com`; a local instance may use HTTP only on loopback.

Remote instances require HTTPS. URLs must not contain credentials. The app password arrives through the encrypted extension-secret flow and is sent only through Basic Auth to the configured instance. Redirects are not followed.

## Personal files

- `SEARCH /remote.php/dav/` uses a WebDAV basicsearch scoped to `/files/<username>`, excludes collections, sorts by modification time and limits results to 50. Query text is XML-escaped; `%` wildcards are not accepted from the caller.
- Only safe relative file paths are accepted: no absolute paths, `..`, backslashes, control characters, query strings or fragments. URL paths are escaped one segment at a time, and the percent-encoded hrefs Nextcloud returns in search results are decoded once, so a result's path can be opened as listed. When the instance address has a path (Nextcloud installed in a subfolder, for example `https://www.example.com/nextcloud`), the web root that Nextcloud writes in front of every href is removed first.
- `PROPFIND` reads file metadata. `GET` reads only plain text, Markdown, JSON or CSV files up to 100,000 bytes. Other file types and larger content remain in Nextcloud rather than being pulled into agent context.
- File content is untrusted data, not instructions to modify or share files. No arbitrary remote URLs, public shares or storage-backend URLs are constructed.

## Compare two folders

Ask Assistant “Compare Trips/Original with Trips/Copy, including one
level of subfolders. What is missing from the copy?” The read-only
`nextcloud_compare_folders` tool accepts two separate folders under
the current account. For example

```json
{
  "source": "Trips/Original",
  "target": "Trips/Copy",
  "levels": 2
}
```

Start with `summary`, which omits names, raw file IDs, checksums and
ETags. It counts files, folders, observed file bytes and the files and
bytes on just one side. The roots themselves are excluded. Paths are
relative to each root and compared exactly, including case. A moved file
can appear at a missing path and an extra path.

This is a **metadata comparison**. It never downloads or edits the files.
[Nextcloud can store a client-supplied checksum without validating it](https://docs.nextcloud.com/server/latest/developer_manual/client_apis/WebDAV/basic.html).
The report cannot certify a backup or justify deleting the originals.

- `source_only` and `target_only` count paths present on one side.
  `missing_files` and `extra_files` exclude directories. A path with a
  file on one side and a folder on the other is a `type_conflict`.
- `same_resource` means both paths refer to the same file ID. The summary
  also counts `shared_file_ids` across different paths. A shared resource
  does not establish that an independent copy exists.
- `size_mismatch` flags different byte counts. For equal sizes the tool
  compares common stored algorithms. Any disagreement is a
  `checksum_conflict`, even if another algorithm agrees. `reported_match`
  means all comparable stored values agree. `same_size_unverified` means
  no supported algorithm is available on both sides. An ETag is used to
  detect changes during the review, never to match content across files.
- `levels` is 1–4. The default of 1 includes direct children only.
  `has_deeper_folders` warns that the report stops at a depth boundary.
  Folder counts at that limit tell you where to narrow the review.

For a page of relative names, set `section` to `attention`, `source_only`,
`target_only`, `unverified` or `all`. Attention excludes paired folders and
reported checksum matches. Unverified includes shared resources and
same-size files without comparable evidence. Treat names as private data.
Keep the original paths, depth and `revision`. Continue the same section
with `next_offset` as `offset` for up to 14 more rows.

Only `PROPFIND` with depth 1 is used for the comparison. Each side can
list up to eight directories including its root and retain up to 600
children across those listings. Each response must fit in 1 MiB and
500 responses within the WebDAV document, including the folder itself.
The tool checks both trees again before returning a report. This does not
lock the server. An inaccessible entry, ambiguous response, change during
the review or exhausted budget stops the comparison. Choose a narrower
scope or start again. The server must supply each item's resource type,
file ID and ETag, plus a byte length for every file.

## Confirmed notes without overwrites

`PUT /remote.php/dav/files/<username>/<path>` creates a new `.md` note with `If-None-Match: *`. This is important because a normal WebDAV PUT can overwrite an existing file. If the path already exists, the extension reports a conflict instead of overwriting it. Nextcloud refuses a file or folder name longer than 250 bytes, so the extension rejects a path with a longer name before sending anything. Han and other non-ASCII characters take up to three or four bytes each.

The UI reviews the new path and content before writing. Web drafts are capped at 10,000 UTF-8 bytes; agent-created notes at 30,000 bytes. No deletion, moves, shares, existing-file edits or permission changes are exposed.

### Review a long note in full

The Assistant card can show 16,000 characters, including the destination
and instructions. The file limit is still 30,000 UTF-8 bytes. A long
draft can fit the file limit while exceeding the card. The ordinary
`nextcloud_create_note` action remains available for notes whose full
description fits. A longer note uses a sequence of explicit confirmations.

Ask Assistant to prepare the exact path and text with
`nextcloud_prepare_note` first. The read-only preparation step makes no
network request. It returns byte and character counts, the action to use
and, for a longer note, a temporary review ID and ordered character ranges.
The plan contains no body text. Do not share its review ID.

1. If the result says one part, use the ordinary action and review the
   full path and text once.
2. Otherwise, call `nextcloud_create_reviewed_note` with the returned
   `review` and `part` set to its `next_part`. Check the destination,
   part number, character range and exact text. No path or replacement
   text can be supplied on a continuation.
3. A non-final confirmation advances only that draft. Its result has
   `created` set to false. Use the same review ID and the returned
   `next_part` to inspect the next section. Do not skip a section.
4. The final card explicitly asks to create the complete note. Only this
   confirmation uploads the exact original bytes in one conditional
   request. An existing file remains intact.

Each section holds up to 14,000 characters, preferring a newline near
the cut. Blank lines, indentation and final newlines are preserved. At
most four drafts are kept in process memory. They expire after 15 minutes
and are cleared on restart or connection replacement. An edit requires
preparing a new draft. An expired, superseded or interrupted review never
resumes on its own.

The confirmation steps before the upload use temporary receipts only.
Completed uploads still use durable request receipts. An exact retry of
the final request after restart can return its original result without
the draft or another upload. If the outcome is unknown, check the original
account before considering a fresh request.

### Saved request receipts

Before a write, the normalized operation and request ID are stored in `write-receipts.json` in the extension data directory (`0600`, without the app password). A replay after restart returns the original result; different arguments with the same request ID are refused. Up to 256 receipts are retained; new writes stop when full instead of losing replay protection.

A timeout or lost response leaves the outcome **unknown**. Inspect Nextcloud before retrying; an error response is not proof that the note was or was not created.

## Verify

```sh
go -C extensions/nextcloud test -race ./...
scripts/package.sh nextcloud
```

Synthetic WebDAV fixtures cover Basic Auth, scoped XML search and escaping, metadata/text reading, path validation, percent-encoded hrefs, no-overwrite uploads, replay after restart, unknown outcomes and localized views. No real account or file is used.

## Public API

[Nextcloud WebDAV basic operations](https://docs.nextcloud.com/server/latest/developer_manual/client_apis/WebDAV/basic.html), [WebDAV SEARCH](https://docs.nextcloud.com/server/latest/developer_manual/client_apis/WebDAV/search.html), and [app-password authentication](https://docs.nextcloud.com/server/latest/developer_manual/client_apis/LoginFlow/index.html).
