package taskapp

import (
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
)

// StoreOf is where the personal page writes item: personal, or nil, the functions shared with tasks, when the item is a
// task that the page may only schedule.
func StoreOf(item modapi.PersonalTodo, personal db.PersonalTodoStore) db.PersonalTodoStore {
	if item.ScheduleOnly {
		return nil
	}
	return personal
}

// SharedEditCheck is check for an edit that does not know the to-do's kind, so it names no personal store. Nil stays nil.
func SharedEditCheck[T any](check func(T) error) func(T) (db.PersonalTodoStore, error) {
	if check == nil {
		return nil
	}
	return func(t T) (db.PersonalTodoStore, error) { return nil, check(t) }
}
