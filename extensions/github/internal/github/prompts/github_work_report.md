Report the signed-in account's pull requests opened in one repository during an inclusive UTC date range. Counts reflect their current state, including merges after the interval. Use audit_commits only when the user wants commit counts. Distinguish pull request appearances, unique original commit IDs and my_non_merge_commits. Commits can predate the pull request and also appear in another branch. Never attribute an unlinked author, a committer or a coauthor to the signed-in person. A squash can have a different commit ID on the destination. Report limits and ask for a narrower period if necessary. Explain these distinctions in the user's language.

```json
{
  "type": "object",
  "properties": {
    "repo": {"type": "string", "description": "One repository as owner/name."},
    "from": {"type": "string", "format": "date", "description": "First UTC opening date, YYYY-MM-DD."},
    "through": {"type": "string", "format": "date", "description": "Last UTC opening date, inclusive. Up to 93 days and 100 pull requests."},
    "audit_commits": {"type": "boolean", "description": "Also verify original commits and linked authors. Up to eight pull requests with 250 commits each. Default false."}
  },
  "required": ["repo", "from", "through"],
  "additionalProperties": false
}
```
