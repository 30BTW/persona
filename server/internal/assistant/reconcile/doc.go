// Package reconcile turns deterministic external facts into reviewable todo-close proposals. It never correlates
// conversational owner utterances (PR2b), never polls an external service, and never changes a todo for inconclusive
// evidence. The only writes are recipient_invalid observations, proposal decisions, and a narrowly gated close callback.
// Owner confirmation, dismissal and automatic close serialize per proposal and linearize via CAS-first proposal
// transitions with durable payload settlement progress so crashes remain recoverable without contradictory states.
//
//persona:layer application
package reconcile
