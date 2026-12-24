# HTML preview reads

Which files beside an `.html` page its preview reads when the page's scripts and network are both on
(`docs/apple/ios.md` "File viewer", `docs/web/web.md` "HTML preview"). With either switch off there is no read scope: `expected.open` says where a reference is read then.
The iPhone (`HTMLReadScope`) and the web (`web/src/lib/html-read-scope.ts`) replay `reads.json`.

## Rules

| Rule | Cases |
| --- | --- |
| The roots are the page's folder and the conversation's folder. | `same_folder_file`, `file_below_page`, `parent_sheet_inside_conversation_folder`, `page_outside_conversation_folder` |
| The conversation's folder is not a root when it is missing, relative, `/`, the home folder or above it, or when the computer's home folder is unknown. `~` is read against the home folder, never doubling a separator at its end (a home folder at `/` or `C:\` gives `/a`, `C:/a`, not a share). | `parent_sheet_without_conversation_folder`, `conversation_folder_is_home`, `conversation_folder_is_file_system_root`, `conversation_folder_above_home`, `home_unknown`, `conversation_folder_with_tilde`, `conversation_folder_tilde_alone`, `conversation_folder_relative`, `conversation_folder_trailing_slash`, `conversation_folder_climbs_to_home`, `conversation_folder_is_page_folder`, `root_home_page_named_from_home`, `root_home_conversation_folder_from_home`, `windows_drive_root_home_page_named_from_home` |
| The page's own folder is always a root, but when it is `/`, the home folder or above it only the files directly in it are read, not its subfolders (only `/` when the home folder is unknown). | `page_folder_is_home`, `page_folder_is_home_subfolder`, `page_folder_is_home_with_conversation_folder`, `page_folder_is_file_system_root`, `page_folder_is_file_system_root_subfolder`, `page_folder_above_home`, `page_folder_home_unknown`, `page_folder_is_home_documents` |
| A computer's path is read as it writes it: backslashes separate names, a drive (`C:/…`) or a network share (`//server/share/…`) is absolute and never climbed above, its root counts as `/` does, and Windows paths compare in any letter case. The verbatim and device forms (`\\?\`, `\\.\`), a drive with no slash after it, a share with no name, and a colon in a name are refused: such a page reads nothing beside it. | `windows_native_same_folder`, `windows_native_parent_inside_conversation`, `windows_native_conversation_is_home`, `windows_home_in_other_letters`, `windows_mixed_separators`, `unc_page_same_folder`, `unc_page_climb_past_share`, `unc_page_in_share_root`, `verbatim_page_path`, `device_page_path`, `drive_relative_page_path`, `colon_in_page_path` |
| A reference loses its query and fragment, then is percent-decoded once, then its backslashes separate names (a separator stays one when a combining mark follows it, `combining_mark_after_separator`); a reference that starts with a slash or a backslash (an absolute or network path), names a scheme or a drive, or has a colon in a name is no local file and is never read. | `backslash_parent_climb`, `backslash_parent_climb_posix_page`, `encoded_backslash_climb`, `encoded_dots_and_backslash_climb`, `doubly_encoded_backslash`, `reference_network_path_backslashes`, `reference_network_path_slashes`, `drive_relative_reference`, `colon_in_reference` |
| A Windows path with a drive (`C:/…`) is absolute, never climbs above its drive, and the drive's root (`C:/`) counts as `/` does. | `windows_same_folder_file`, `windows_parent_sheet_inside_conversation_folder`, `windows_conversation_folder_is_home`, `windows_conversation_folder_is_drive_root`, `windows_climb_past_the_drive`, `windows_page_in_drive_root`, `windows_page_in_drive_root_subfolder` |
| What the page itself asks for once it runs (the iPhone's page address) is held to the page's folder alone, by the same check; the conversation's folder only widens the files read in first. | `expected.script` in every case |
| A reference resolves from the folder of the file that makes it (the page, or a style sheet), percent-decoded, without its query or fragment. | `percent_encoded_space`, `encoded_slashes_climb`, `encoded_dots_climb`, `query_and_fragment`, `nested_sheet_reference` |
| With no read scope and the home folder unknown, a page named from it (`~/…`) asks for its files as written (`~/…`), each refused as for any page, and nothing that climbs out of the home folder, by the page's path or a reference; with the home folder known it reads by full paths. | `home_page_known_home`, `home_page_unknown_home`, `home_page_unknown_home_climb_inside`, `home_page_unknown_home_climb_out`, `home_page_unknown_home_back_into_a_folder_named_tilde`, `home_page_unknown_home_refused_reference`, `home_page_unknown_home_page_climbs_out`, `home_page_unknown_home_nested_sheet`, `home_page_unknown_home_nested_sheet_climb_out`, `home_page_unknown_home_back_into_a_folder_named_double_tilde`, `home_page_unknown_home_page_is_home`, `home_page_unknown_home_refused_page`, `home_page_unknown_home_share_reference`, `home_page_unknown_home_share_reference_slashes`, `home_page_unknown_home_encoded_climb_out`, `home_page_unknown_home_encoded_backslash_climb_out`, `home_page_unknown_home_combining_mark_after_separator`, `home_page_unknown_home_name_starting_with_combining_mark` |
| A file is read only when it lies below a root, no folder or file name below that root starts with a dot, and its extension (any case) is one of `types`. | `outside_every_folder`, `climb_to_system_folder`, `hidden_folder_below_page`, `hidden_folder_below_conversation`, `hidden_file`, `not_a_web_type`, `upper_case_extension`, `nested_sheet_reference_outside`, `folder_reference` |

The computer confines the same read again with links followed (`file/download`'s `within`, `docs/protocol/protocol.md`);
these cases cover only what the apps decide from paths.

## Structure

- `reads.json`: `{"version": 1, "types": [...], "cases": [...]}`.
- `types`: the file extensions a page may load, compared case-insensitively. Each client's list must equal it.
- `input.page`: the page's path on the computer. `input.cwd`: the conversation's folder, or `null`. `input.home`: the
  computer's home folder, or `null`. `input.ref`: the reference as written. `input.dir` (optional): the folder of the
  file that makes the reference, when it is not the page's folder; it may be written from the home folder (`~/…`), which
  only `expected.open` reads (with a read scope it gives no path).
- `expected.roots`: the folders the page may read in, the page's folder first, each `{"folder", "subfolders"}` (`false`:
  only the files directly in it). `expected.path`: where the reference points, or `null` when it is no local file. `expected.read`: whether the preview reads it in first. `expected.script`: whether the page may read it once it
  runs (the iPhone's page address; the web has no such path).
- `expected.open` (optional): where the reference is asked for with no read scope (either switch off), or `null`
  when it is not read; a page named from an unknown home folder (`~/…`) asks for it as written (`~/…`). Both clients replay
  it (`unscopedPageFolder` / `unscopedRef` on the web, `unscopedPageFolder` / `unscopedPath` on the iPhone).
- All paths are made up.

## Verification

- iPhone: `swift test --package-path apple/Packages/PersonaKit --filter HTMLReadScopeTests`
- Web: `cd web && npx vitest run src/lib/html-read-scope.test.ts`

## Adding a case

Add it to `reads.json` with a unique snake_case `name`, then run the commands above.
