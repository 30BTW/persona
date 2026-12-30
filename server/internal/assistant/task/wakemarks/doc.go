// Package wakemarks owns the durable idempotency markers for todo after-ready, PR-merge, parent-closeout and covered-by wake signals. Each marker family has its own lock, loaded flag and stored map; the package never takes the todo-book lock itself and only reads closed/missing todos through the callback the root supplies.
//
//persona:layer library
package wakemarks
