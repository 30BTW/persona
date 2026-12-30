//persona:layer library
package record

import (
	"reflect"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// CloneDeep returns a deep copy of p's exported reference members.
func CloneDeep[T any](p *T) *T {
	if p == nil {
		return nil
	}
	cp := *p
	DeepCopyExported(&cp)
	return &cp
}

// CloneSlice returns an independent slice, preserving nil versus an empty non-nil slice.
func CloneSlice[T any](values []T) []T {
	if values == nil {
		return nil
	}
	out := make([]T, len(values))
	copy(out, values)
	return out
}

// DeepCopyExported replaces every exported pointer, slice, map and interface reachable from v with an independent
// copy. The caller has already copied the struct value, so unexported identity fields keep their shallow-copy semantics.
func DeepCopyExported[T any](v *T) {
	if v == nil {
		return
	}
	deepCopyValue(reflect.ValueOf(v).Elem())
}

func deepCopyValue(rv reflect.Value) {
	if !rv.IsValid() || !rv.CanSet() {
		return
	}
	switch rv.Kind() {
	case reflect.Pointer:
		if rv.IsNil() {
			return
		}
		cp := reflect.New(rv.Elem().Type())
		cp.Elem().Set(rv.Elem())
		deepCopyValue(cp.Elem())
		rv.Set(cp)
	case reflect.Slice:
		if rv.IsNil() {
			return
		}
		cp := reflect.MakeSlice(rv.Type(), rv.Len(), rv.Cap())
		for i := range rv.Len() {
			cp.Index(i).Set(rv.Index(i))
			deepCopyValue(cp.Index(i))
		}
		rv.Set(cp)
	case reflect.Map:
		if rv.IsNil() {
			return
		}
		cp := reflect.MakeMapWithSize(rv.Type(), rv.Len())
		iter := rv.MapRange()
		for iter.Next() {
			key := iter.Key()
			value := reflect.New(iter.Value().Type()).Elem()
			value.Set(iter.Value())
			deepCopyValue(value)
			cp.SetMapIndex(key, value)
		}
		rv.Set(cp)
	case reflect.Interface:
		if rv.IsNil() {
			return
		}
		value := reflect.New(rv.Elem().Type()).Elem()
		value.Set(rv.Elem())
		deepCopyValue(value)
		rv.Set(value)
	case reflect.Struct:
		if rv.Type() == reflect.TypeOf(time.Time{}) {
			return
		}
		for i := range rv.NumField() {
			field := rv.Field(i)
			if field.CanSet() {
				deepCopyValue(field)
			}
		}
	}
}

// CloneHeldMessages returns an independent copy of held messages and their image slices.
func CloneHeldMessages(messages []assistantwire.RewindHeld) []assistantwire.RewindHeld {
	if messages == nil {
		return nil
	}
	out := make([]assistantwire.RewindHeld, len(messages))
	for i, message := range messages {
		message.Images = CloneSlice(message.Images)
		out[i] = message
	}
	return out
}
