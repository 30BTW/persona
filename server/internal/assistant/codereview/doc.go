// Package codereview owns the explicit independent code-review workflow helpers (#1808): decoding optional one-shot
// reviewer overrides, resolving launcher/model/effort precedence against review.code model configuration, enforcing
// read-only reviewer compatibility before worktree snapshots are created, listing read-only reviewers, extracting
// genuine user asks, and formatting cross-client Markdown fallback cards and answer classification.
//
//persona:layer application
package codereview
