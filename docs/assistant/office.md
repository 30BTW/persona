# Generating Office files (`office` extension, #1300)

The generator the assistant and Agents use to create Word, PowerPoint and Excel files; it is M9 of #1289. The file is generated on that machine. When the reply contains its absolute path, the App shows it as a card under the reply
(a thumbnail of the first page, the file name, a type such as "Word document", #1543, see `docs/apple/ios.md` ("File viewer (2026-10-31)", **Images viewed this turn and document cards**)); tapping it opens the M1–M3 preview.
Office file generation is delivered purely through the optional official `office` extension (`extensions/office`), which provides the `persona-office` skill and its platform `bin/office` program (see "skill" below). Fresh environments do not bundle or list a built-in `persona-office` skill or `personad office` command.

## Why it ships as a standalone Go binary

The hub machine that runs the assistant does not necessarily have Node, pip / venv or LibreOffice (observed: Ubuntu lacks `ensurepip`, and Claude Code is a native binary).
Approaches that depend on python-docx / python-pptx (lxml, which needs compiling) or Node's docx / pptxgenjs do not run there, and the environments on the various computers are not complete either.
The official `office` extension (`extensions/office`, sharing its Go implementation with `server/extensions/office`) ships prebuilt standalone executables per platform with zero runtime dependencies.
The generator writes Office Open XML directly and parses Markdown with goldmark (MIT). Anthropic's docx, pptx and xlsx skills inspired the self-check after writing, formulas in tables and consistent layout. No content was copied.

## skill (persona-office)

`persona-office` is no longer embedded as a built-in skill in `personad` (#49307); install the official `office` extension from the extension market when you need Word / PowerPoint / Excel generation. Its `SKILL.md` explains when to use it, how to write the source file, to look at `check` after generating, and to write the file's absolute path in the reply.

Who gets it (decided by the user 2026-11-04): **only the assistant and Agents started by Persona**, once the official `office` extension is installed and granted. It is not written into the machine's user-level Claude / Codex skills directories, so sessions the user opens themselves are unaffected.

- Assistant: installed into its directory by `assistantskills.Sync` (`.claude/skills`, `.agents/skills`; the Codex assistant via extraRoots) when the official `office` extension is granted.
- Claude Agents started by Persona: when node starts, it writes the Agents' plugin (`<node dir>/agent-plugin/<version>`, `assistantskills.WritePlugin`; built-in `ForAgents` is empty by default, and extension skills for Agents live in `agent-plugin/extension-skills`),
  and the launch command adds `--plugin-dir` with that version's directory. Like `--mcp-config` and Persona's hooks plugin, it applies only to that one session. Once the official `office` extension is installed, it appears inside the session as `persona:persona-office`.
  - Added only for Claude Code 2.1 and later (`pluginMinVersion`): older versions reject unknown flags and the whole launch fails. If the version cannot be queried, it is not added either and the launch proceeds as before.
  - The version is queried once on every hello; at launch it is queried again only if more than 10 minutes have passed (each query starts a login shell).
  - Versioned since #16265: `<version>` is the hash of the built-in skills, or, once the node keeps extension skills for Agents (`agent-plugin/extension-skills`, `docs/extensions/extensions.md` "Skills for Agents on every computer"), a hash of the built-ins and each of those skills' digests. A version directory is written once and never changed in place, so a running session keeps the skills and the program path it started with while a newer node, or a new set of extension skills, writes the next version beside it; new starts and resumes take the current one. The current and the two versions before it are kept (`.persona-plugin-versions` lists them, the current first); older ones, and the unversioned plugin older nodes wrote into `agent-plugin` itself, are removed best-effort. `personad node doctor` reports that old layout as stale (`unversioned`) until the node restarts or `--fix` runs.
- Codex Agents started by Persona: not included yet. We have not found a way to add a skills directory per session for Codex without writing `CODEX_HOME/skills`.

### No approval every time

The generate command does not pop an approval card on the user's phone: when Persona starts claude with the granted `office` extension skill in place, it allows this one command with `--allowedTools`, matching only the absolute path and valid only for that session.
- Agents started by Persona: `Bash(<node dir>/agent-plugin/<version>/skills/persona-office/bin/office *)`, added together with the `--plugin-dir` that loads the plugin (Claude Code 2.1 and later).
- Assistant: the same rule for `.claude/skills/persona-office/bin/office` in its directory, appended after its existing `--allowedTools mcp__persona`.
- Which granted programs get the rule is one table in `assistantskills` (`builtinRules`, the `grant` field), not something a manifest declares. The node issues a rule only for a copy that still hashes to the granted digest (`assistantskills.NoAskAssistantPrograms` / `NoAskPluginPrograms`): the skill and program are a real directory and file, reached through no link, in a directory with the node's grant record. Otherwise the command asks like any other; the next sync restores the granted copy.
- The name stays reserved (#16265): a skill called `persona-office` in the user's space (`~/.persona/skills`, imported ZIPs included) or from an ungranted extension is never linked or copied in, so it cannot claim the name or inherit the rule. The node logs that it was skipped. Only the official `office` package's granted skill may hold `persona-office` ("From the office extension" below).
- Not written into any settings file. Sessions the user opens themselves are unaffected, and the launcher's own `--settings` still applies (since #1462 Persona only passes `--settings` to managed launchers).

Why it works this way (tried on real claude on 2026-11-04):
- Not the skill's `allowed-tools`: with it, invoking the skill itself needs approval (rejected outright under `-p`), and rules hard-coded in SKILL.md cannot carry each machine's paths.
- Not a wildcard like `*/persona-office/bin/office`: an Agent could write a same-named executable in its own directory (no prompt under acceptEdits) and it would be allowed. We tried it and it really ran. Matching only the absolute path blocks this.
- Not written into Persona's settings file: since #1462 most launches no longer pass it.
- Claude Code splits commands chained with `;` or `&&` and checks each one; files under `.claude/` are not modified without asking either. So the assistant's copy cannot be swapped silently.
- `-o` can only write files of the same kind (`.docx` / `.pptx` / `.xlsx`), so one allowed command cannot overwrite files like `~/.zshrc`.
- That is why SKILL.md requires one file per command and the program's absolute path written out, not assembled from shell variables.

### From the office extension

The generator lives in the optional official `office` extension (`extensions/office`, #16265, #49307). Its package has a skill named
`persona-office` with a program `office` (`bin/office`, `bin/office.exe` on Windows, see `docs/extensions/extensions.md`
"Programs in a skill"). Once installed from the official market and granted by the manager, that skill is delivered to the assistant and to
the Agents Persona starts on every computer.

- **Who gets the grant**: only the package of extension `office` installed from the official market and verified with
  the official signing key or a retired one (`officialPackage` in `server/internal/extmgr`). A package under
  `personad extension dev`, a local upload or a private market's package is not granted, and neither is one whose
  skill lacks the program `office`. Before the manager has first read its markets (just after it starts), the
  package's own record decides alone (installed from a market, the official or a retired signing key), so the
  assistant does not drop the granted skill and take it back; the Agents' round waits for the markets.
- **The table is the host's**: which reserved name may be granted, to which extension, and which of its programs run without
  asking is one table in `assistantskills` (`builtinRules`, the `grant` field), not something a manifest declares. The
  manager grants only what that table names, and says so with `granted` on the skill it sends (`assistant.prepare`'s
  `plugin_skills`, `agent.skills.apply`, `docs/protocol/protocol.md`); the node takes a grant only for the extension and
  programs its own table names, and records what it took beside the copies (`.persona-skill-grants`, `.persona-grants`
  in a plugin version).
- **No card for its program**: the program runs without an approval card only at the exact path the node wrote it to,
  and only while that copy still hashes to the digest granted: `Bash(<skill>/bin/office *)`, the program run directly
  with no shell in between. The assistant gets
  the rule for its copy in `.claude/skills`, an Agent for the copy in its plugin version. A changed or moved copy, or
  one reached through a link, gets no rule and asks like any other command; the next sync copies the granted skill in
  again. A running assistant reads its rules only at start, so when they change (the grant comes, its copy changes or
  goes) its next message resumes it in a fresh process. An update keeps the granted copy in its place until the new
  one has arrived.
- **The name stays reserved**: no other extension's skill, no skill an extension writes into its data directory and
  no skill of the user's takes `persona-office` (names are compared with case and Unicode form folded). The manager
  leaves such a skill out and logs it once; with the grant, the office package's skill replaces a user's skill of the
  name too.
- **Removing or upgrading**. Switching the package off, switching its skill off or uninstalling it stops the grant and
  removes the `persona-office` copy on the next sync until the official package is enabled again. Upgrading from an older
  `personad` that wrote a built-in `persona-office` copy removes that stale copy (and its legacy shell wrapper) cleanly
  on the next `Sync` / `WritePlugin`.
- **Module flag**: the official `office` package supplies `module.office` through the host's `ExtensionModules` list; while
  installed, its enabled state and skill switch decide the flag.
- **Not verified yet**: the Windows rule (`bin\office.exe`) has not been tried on a Windows machine. If Claude Code does
  not match it, the command shows the approval card as any other would.
- **Open defaults** (the maintainer's to decide in #16265): existing hubs do not install the office package
  automatically, and `agents: true` stays limited to packages from the official market or under `personad extension
  dev`.

## Commands

| Command | What it does |
| --- | --- |
| `<skill>/bin/office docx <file.md> [-o out.docx] [--title T]` | Word document, A4 |
| `<skill>/bin/office pptx <file.md> [-o out.pptx] [--title T]` | 16:9 presentation |
| `<skill>/bin/office xlsx <file.json\|file.csv> [-o out.xlsx]` | Excel workbook |
| `<skill>/bin/office check <file.docx\|.xlsx\|.pptx>` | Reads the structure back, ours or anyone else's |

- Without `-o`, the output goes next to the input with the matching extension. After writing, it prints JSON: `file` (absolute path), `bytes`, `check` (same as the check result).
- It never writes over its input and takes no Office file as input (`docx notes.docx`, or `-o` naming the input by any path, exits 2). It replaces the output in one step (a temporary file beside it, renamed over it), so a failed write leaves the earlier file as it was; the output's folder must be writable. A link at `-o` is replaced, not written through. A new output gets 0644 less the umask; a replaced one keeps its mode, and one you cannot write (made read-only, say) is left alone and the command exits 1.
- Exit codes: 0 success, 1 failure (one line of reason on stderr, e.g. image not found), 2 bad usage.

## What to write

**docx (Markdown)**:
- Supported: `#` to `###` headings (deeper ones count as level three), paragraphs, **bold** / *italic* / `code` / ~~strikethrough~~ / links, ordered and unordered lists (nestable; an ordered list starts from its own first number), GitHub tables (first row is the header, column alignment follows `:---:`), code blocks, quotes, task-list checkboxes, `---` (page break).
- Images `![caption](path relative to the Markdown file)`: PNG / JPEG / GIF only, scaled at most to the page width. Remote images are not downloaded; only the caption text is kept.

**pptx (Markdown)**:
- Slides: if there is `---`, split on it; otherwise each `#` / `##` heading starts a slide. The first heading on a slide is its title.
- Cover: if the first slide has only a `#` heading and paragraphs, it becomes a cover, with the paragraphs as subtitle.
- Body: lists are bullet points (numbered lists keep their numbers); other paragraphs are lines without bullets.
- Images and tables: one image and one table per slide (later ones are left out). With text, the image goes on the right and the table below. With both, the picture is on the right and the words and the table share the left column.
- Font size: shrinks automatically with the amount of text on the slide (24 → 20 → 18 → 14 pt). Many viewers do not auto-shrink text the way PowerPoint does while editing.

**xlsx (JSON or CSV)**:

```json
{"sheets":[{"name":"Sales","header":["Month","Revenue","Date"],
  "rows":[["Jan",1200.5,"2026-01-31"],["Total","=SUM(B2:B2)",null]],
  "widths":[10,14,12],"formats":["","#,##0.00","yyyy-mm-dd"],"freeze":true}]}
```

- Cells: text, numbers, `true` / `false`, `null` (empty), or a formula starting with `=`.
- The header is bold, with a light background, and frozen (`freeze: false` turns that off). Column widths default to the content; a CJK character counts as two characters wide.
- `formats` are per-column Excel number formats. When a format looks like a date (contains `yy`, `dd` or `mmm`), text like `"2026-01-31"` becomes a real date.
- The 1900 date system starts at `1900-01-01`; earlier or invalid date strings stay text.
- Sheet names have characters Excel rejects removed, are truncated to 31 characters, and duplicates get a sequence number.
- Excel's limits: 32,767 characters of text in a cell (counted in UTF-16 as Excel does, so most emoji count two), 8,192 characters in a formula after its `=`, 16,384 columns (A to XFD) and 1,048,576 rows with the header. Past them the command writes nothing and names the sheet and the cell or row count (`sheet "Data": A1: 40000 characters, an Excel cell holds at most 32767`) rather than leave Excel to truncate or drop data; this applies to CSV too. Text that `&` joins past a cell's limit is `#VALUE!`, as in Excel.
- CSV: the first row is the header. Numeric-looking fields become numbers when the workbook keeps their value: integers such as long IDs must survive exactly, while decimals and exponents may round to the 15 significant digits a spreadsheet keeps (a float written as `0.30000000000000004` becomes `0.3`). IDs with leading zeros such as `007`, non-finite values, integers that would lose digits and decimals that would change further (underflow, subnormals) stay as their original text.
  Text that starts with `=` stays text, header included (an exported `=HYPERLINK(…)` must not run when the file opens); write formulas in the JSON form.

## Formula values

Formulas in the workbook are computed at write time and their values written into the file, like Excel does on save (`formula.go`). Many viewers (QuickLook, the App's preview, many web viewers) do not compute formulas; they only show the stored value, and with no value the cell is blank.

Cached range evaluation is bounded to 65,536 cells per range and 262,144 across the workbook. A formula exceeding either limit, or referring outside Excel's sheet bounds, is kept without a cached value for a spreadsheet application to calculate. Dependent formulas whose values cannot be established are also left uncached.
Excel and Numbers still recompute everything on open (`fullCalcOnLoad`).

- Supported: `+ - * / ^ & %`, comparisons, cells and ranges (other sheets too: `Sheet!A1`, `'with space'!A1:B2`), and SUM AVERAGE MIN MAX COUNT COUNTA ROUND ABS IF IFERROR AND OR NOT.
  `ROUND` follows Excel's 15 significant digits: `2.345` rounds to `2.35`.
  Arguments are read as Excel reads them: SUM, AVERAGE, MIN, MAX and COUNT take only the numbers of a reference; typed-in
  arguments also count when they are `TRUE` / `FALSE` or text that reads as a number. AND and OR skip a reference's blanks
  and text (`#VALUE!` when nothing is left to judge).
- When another function appears (VLOOKUP etc.), that formula gets no value and is left for Excel to compute; it will be blank in viewers that do not compute formulas.
- Circular references are written as `#REF!`.

## How it was verified

- Unit tests in `server/extensions/office` and `extensions/office/internal/office`: every part's XML is valid; content, numbering, images, tables and formula values are all present; check can read them back.
- Synthetic samples cross-checked on macOS (2026-11-04):
  - QuickLook thumbnails: documents, every kind of slide, and workbook formula values all display correctly.
  - `textutil` reads the docx.
  - python-docx / openpyxl / python-pptx open them without errors and read the headings, tables, images, freeze, number formats, dates and cached formula values.
- Worked around several QuickLook limitations:
  - Table borders and widths are written on the table itself, not only in the style.
  - One numbering definition per ordered list, no `startOverride`.
  - Page breaks use "page break before" on the next paragraph, not a break character: QuickLook shows a break character as a box.
- QuickLook still shrinks table column widths to fit the content; in Word they span the full page width.
