# Find a pull request outside the Inbox

Open the GitHub page or ask the assistant to look up the pull request.
Filtering the Inbox leaves both ways of reading your repositories available.

For future notifications, check the repository list first. An empty list includes all
repositories. Exclusions apply afterwards, including to repositories matched by an
organization-wide rule. A filter change leaves existing Inbox items untouched.

[Inbox settings](../../extensions/github/persona-extension.json) · [Filter examples](../../extensions/github/internal/github/filter_test.go)

## Compare pull request checks

Ask “Which checks failed on this pull request, and did they also fail on
the target branch?” Use `github_check_compare` in Assistant or
`check_compare` in the read catalog. For example

```json
{"repo":"example-org/example-repo","number":17,"section":"attention"}
```

This compares the submitted commit of an **unmerged** request with the
current tip of its target branch. It works for drafts. Read `head` and
`target` for the exact commits. The comparison excludes any temporary
test merge. It never starts a workflow, posts a review or changes a branch.

### Understand the evidence

The connector requests GitHub's [latest check runs](https://docs.github.com/en/rest/checks/runs#list-check-runs-for-a-git-reference)
and [combined commit statuses](https://docs.github.com/en/rest/commits/statuses#get-the-combined-status-for-a-specific-reference).
The two sources stay separate. For a check run, the application ID and
exact check name must both match. For a commit status, the context matches
without regard to case. An empty status list contributes zero checks even
when the aggregate status says pending.

- A unique pair can fail on both commits, pass only on the target or pass
  only on the head. Look at the original status and conclusion. Two
  failures can have unrelated causes.
- `head_only` and `target_only` mean there was no matching identity on
  the other commit. Branches can trigger different jobs. This does not
  establish that a required job was omitted.
- If multiple jobs share the same name and publishing app on either side,
  their entries stay separate as `ambiguous`. A missing application is
  `unattributed`. Summary counts for these categories count individual
  entries. Counts for paired checks count pairs.
- `failed` includes failures and timeouts. A cancellation, skipped run,
  required action, stale result, neutral result or unknown outcome has
  its own count. No classification establishes merge readiness, required
  checks or the cause of a failure.

### Find specific checks

The default `attention` section starts with head failures and includes
action requests, unknown outcomes, stale runs, cancellations and work
still pending. Choose `failed`, `cancelled` or `pending` to see just that
head outcome. `changes` lists pairs whose status or conclusion differs.
`unpaired` includes ambiguous entries and entries without an identified
publisher. `all` includes everything. Total counts always cover both
complete observations returned by the endpoints.

Each answer includes up to 20 rows within 32 KiB. Keep the same section,
repository and pull number. Copy `next_offset` as `offset` with `revision`.
The revision covers all rows, including those outside this page. Start
again if either commit, check evidence or account changes. The two reads
are observations and cannot lock a running workflow.

Up to 300 latest check runs and 300 commit statuses are read per commit.
The check-run endpoint itself can limit evidence to the most recent
1,000 suites. The comparison stops on inconsistent pages, a local limit
or a low API quota. It does not retrieve logs or annotations or return
status descriptions, output summaries or remote links. Use `github_checks`
separately if the owner wants to investigate job logs.

## Check the scope of a pull request

Ask “Why does this pull request show so many files? Compare it with the
target branch now.” Use `github_pull_scope` in Assistant or `pull_scope` in
the read catalog. Supply one repository and a pull request number, for example
`{"repo":"example-org/example-repo","number":17}`. The tool never posts a
comment, submits a review, updates a branch or merges anything.

The result puts GitHub's reported file and line counts beside a separate
comparison. A count difference alone cannot explain its cause. In particular,
equal counts cannot prove two patches are identical.

| Scope | Evidence |
| --- | --- |
| `current_base` | For an unmerged request, resolve the target branch now and compare the proposed head with their common ancestor. This includes draft and closed unmerged requests. |
| `merge_first_parent` | The recorded integration commit has two parents and the second is the submitted head. Compare the first parent to that merge commit. This can include conflict resolutions. |
| `integration_commit_only` | The recorded integration commit has one parent. This may be a squash or the final commit of a rebase. Report that single commit's changes only. |

`reported_base` is the base ID from the pull request. `comparison_base` and
`comparison_tip` identify the actual comparison. `merge_base` is its common
ancestor. When branches diverge, the file list describes the proposed side
of that ancestor. Commits found only on the target branch do not become
proposed work. An unmerged request's temporary test merge is ignored.

Read `changes` for the observed file count, line additions and deletions,
and one page of path metadata including previous names. The report omits
patch text, commit messages, review prose and account names. For comparable
complete results, `observed_minus_reported` subtracts the reported counters
from the observed ones. A negative file difference means the comparison
found fewer files. For a single integration commit the report omits this
difference and uses `commit_only`.

### File coverage and navigation

GitHub's [comparison endpoint](https://docs.github.com/en/rest/commits/commits#compare-two-commits)
returns up to 300 changed files on the initial page. At that ceiling
`changes.complete` is false. The observed totals are lower bounds even if
they happen to match the reported counts. Additional commit pages do not
supply the remaining files. The line totals for a particular integration
commit, when available, are labeled separately.

Use `changes.next_offset` as `offset` together with the same repository,
number and `revision` to continue. Pages hold up to 30 paths within the
response byte limit. If a selection, account or source changes, start from
the first page. An unavailable branch or inconsistent response produces
an error. The connector does not substitute a similarly named tag or a
cached base for a missing branch.

The reader checks the [branch reference](https://docs.github.com/en/rest/git/refs#get-a-reference)
and [pull request metadata](https://docs.github.com/en/rest/pulls/pulls#get-a-pull-request)
using the existing authenticated connection. It verifies the account and
the mutable inputs again before returning each result.

## Return to a pull request after reviewing it

Ask Assistant “What changed in example-org/example-repo pull request 17 since my
last review?” Then ask for a file by its current or previous path. To review
the whole pull request, ask for the full diff.

Version 0.7 of the marketplace connector adds `github_review_changes`. Its
read-only catalog name is `review_changes`. Both return the same JSON. The
first call takes `repo` and `number`. To read another page, pass `next_offset`
as `offset`. To inspect a single file, pass `path` in place of `offset`.
Include the returned `head` and `review.review_id` in either follow-up. If either
has changed, start a fresh comparison. The tool never posts or submits a review.

### What the comparison means

The connector checks the signed-in account's numeric ID. It selects that
person's latest submitted review by submission time, using the higher review ID
to break a tie. Pending drafts are skipped. A comment or a dismissed review
still identifies a commit the reviewer saw. No result implies approval.

| Outcome | How to proceed |
| --- | --- |
| `changes` | Read the file counts and request a patch for the path of interest. The reviewed commit is an ancestor of the current head. |
| `unchanged` | The reviewed commit still heads the pull request. New discussion or a changed target branch can still require attention. |
| `no_submitted_review` | No submitted review by this account was found. Read the full pull request. |
| `incomplete_review_history` | The review list exceeds 500 records. Check the reviews on GitHub. |
| `rewritten_history` | The reviewed commit is no longer an ancestor. The result includes the common ancestor and commit counts. Read the current full diff before reviewing again. |
| `comparison_unavailable` | GitHub could not compare the two commits. The previous commit may no longer be available. |

GitHub returns up to 300 files on the first comparison page. At that limit
`comparison.changes.complete` is false and the observed counts are lower bounds.
The tool returns up to 30 paths per answer, ordered by current path. A missing
path in a partial list has selection `not_in_returned_files`. When an old name
also identifies another file, `ambiguous_path` prevents a guess. GitHub can
omit a patch for a binary or large file. The tool marks an omitted patch
`unavailable` and a locally shortened patch `truncated`. Patches are capped
at 20,000 bytes and comparison JSON at 32 KiB.

Each request rechecks the review list, head and account before returning a
result. A changed credential or an inconsistent read discards the result.
The connector uses its existing authenticated GET requests, a 25-second
deadline and no new storage or permissions.

## Count my contributions to one repository

Ask Assistant “Which pull requests did I open last week in
example-org/example-project? How many were merged?” To check commit
authorship, add “How many distinct non-merge commits are linked to me?”

The report selects pull requests **opened** by the signed-in GitHub account
within the requested UTC dates, including both endpoints. It uses the
current state of those requests. A change opened on Friday and merged the
following Monday counts as merged in Friday's report. A request opened
earlier and merged on Friday is outside that report.

Drafts, open requests ready for review, merged requests and closed requests
without a merge each have their own count. A closed draft appears with
the closed requests. The report includes numbers and dates. Titles, review
text, account names, email addresses and commit messages stay out.

### Read a commit audit

A pull request can contain another person's work. The same commit can also
appear in more than one pull request. For example, two requests with four
and three commits can have seven appearances but only six unique commits
if they share one. Three commits linked to you, including one merge, give
two non-merge commits linked to you.

| Field | Meaning |
| --- | --- |
| `appearances` | The sum of the commit counts on the selected pull requests. |
| `unique` | Each original commit ID counted once across the selected requests. |
| `present_in_multiple_pulls` | Unique IDs seen on two or more of those requests. |
| `authored_by_me` | Unique commits whose author GitHub links to the signed-in account. |
| `other_linked_authors` | Unique commits GitHub links to another author. |
| `unlinked_authors` | Unique commits without a linked GitHub author. |
| `merge_commits` | Unique commits with more than one parent, across all authors. |
| `my_non_merge_commits` | Unique commits linked to you as author with at most one parent. |
| `in_merged_pulls` | Unique IDs that appear in at least one merged pull request. |
| `only_in_unmerged_pulls` | Unique IDs found exclusively on pull requests that have not merged. |
| `in_both` | IDs on both merged and unmerged requests, already included in `in_merged_pulls`. |

The audit uses the commits listed on the original pull requests. A squash
or rebase can give the default branch different IDs. Commit dates can fall
outside the opening window. The report does not infer authorship from a
committer, name, email address or coauthor line. It cannot measure time
spent or credit every kind of collaboration.

### Scope and limits

Use `github_work_report` in Assistant or `work_report` in the read catalog.
Supply `repo` as owner/name, plus `from` and `through` as YYYY-MM-DD.
The range can cover 1–93 days and up to 100 pull requests. Set
`audit_commits` to true for a period containing at most eight requests
and up to 250 commits per request. A summary makes four reads. An audit
adds two detail reads and up to three commit pages per pull request.

Choose a shorter range when the report is too large. A request with
more than 250 commits needs a separate review. Adding unique counts
from separate ranges can count the same commit twice.

GitHub search can take time to index recent changes. The report checks
the account and search results again before returning. An audit also
checks both branch tips and the size of each commit list. If a read fails
or changes during collection, retry the complete report. An incomplete
result never appears as zero.
