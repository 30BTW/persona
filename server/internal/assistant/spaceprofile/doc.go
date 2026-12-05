// Package spaceprofile models space defaults, supervision, and workspace boundaries for assistant spaces (the unified
// dispatch and supervision design, section 3.5, G22/G24).
//
// Capabilities are shared across spaces: a space supplies defaults and configuration rather than capability blocks.
// SpaceProfile defines:
//   - a space's supervisor conversation (set in a track's config_override as "supervisor" beside its kind's
//     supervision option; the one source of a space's supervisor on a card's custody chain),
//   - each space's default list scope (own space by default, while supporting explicit main, named-space, or
//     cross-space listing), and
//   - its permitted agent working-directory root (defaulting to "<space dir>/work/"), unifying agent directory checks
//     so the space directory itself stays reserved for assistant conversations while subagents may run under the
//     space's workdir root.
//
//persona:layer core
package spaceprofile
