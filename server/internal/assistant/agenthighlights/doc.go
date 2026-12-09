// Package agenthighlights ranks eligible Agent sessions into explainable Highlights tiers.
//
// Needs you lists the sessions that wait on the owner first (a counted Needs you row, an unmuted awaits reply), then
// the owner's own unmuted sessions that stopped on an error or a restart, were last active less than a day ago and
// were not opened since: a stop older than that, a muted one, or one of a task Persona supervises for the owner (its
// supervisor resumes or reports it) is a stopped session like any other. Focused scores the rest with half-life decay and lists the owner's
// own sessions, and pinned ones, before the sessions Persona supervises for them, so a busy fleet of task sessions
// never pushes the owner's own work out of the list; an own session the owner messaged in the last three days stays in
// Focused however low it scores. Recently viewed is the folded fallback for quiet sessions opened in the last week.
//
//persona:layer core
package agenthighlights
