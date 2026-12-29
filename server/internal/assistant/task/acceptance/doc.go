// Package acceptance owns what a task's owner is asked to settle and what was done about it: the turn each task's
// decision actions take, the reviews the owner chose Don't handle on, and the ones they put off. The tables, their lock
// and the saves with their undo are private; callers bring what they know of the to-do and act on what they are told.
//
//persona:layer application
package acceptance
