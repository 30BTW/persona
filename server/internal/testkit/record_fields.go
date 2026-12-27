package testkit

import (
	"reflect"
	"testing"
	"time"
)

// Field is the field called name of the struct that record points to, settable also when it is not exported.
func Field(record any, name string) reflect.Value {
	f := reflect.ValueOf(record).Elem().FieldByName(name)
	return reflect.NewAt(f.Type(), f.Addr().UnsafePointer()).Elem()
}

// FieldSample is a value of type t with who in it. The samples for two names of different lengths differ, but for
// true. It is the zero value for a type it cannot fill, such as a struct with no exported field.
func FieldSample(t reflect.Type, who string) reflect.Value {
	v := reflect.New(t).Elem()
	switch kind := t.Kind(); {
	case t == reflect.TypeFor[time.Time]():
		v.Set(reflect.ValueOf(time.Unix(int64(len(who)), 0).UTC()))
	case kind == reflect.String:
		v.SetString(who)
	case kind == reflect.Bool:
		v.SetBool(true)
	case v.CanInt():
		v.SetInt(int64(len(who)))
	case kind == reflect.Pointer:
		v.Set(reflect.New(t.Elem()))
		v.Elem().Set(FieldSample(t.Elem(), who))
	case kind == reflect.Slice:
		v.Set(reflect.Append(v, FieldSample(t.Elem(), who)))
	case kind == reflect.Struct:
		for i := range t.NumField() {
			if t.Field(i).IsExported() {
				v.Field(i).Set(FieldSample(t.Field(i).Type, who))
			}
		}
	}
	return v
}

// FieldRule is what a rule for making one record of two leaves in a field: own is the field of the record there is, in
// that of the one that comes to it, and both what the two make when they are combined.
//
//	own, in   that one's, also when it is empty    own|in, in|own   the first of them that has one
//	none      empty                                own+in, in+own   both lists, in that order
//	max       the higher number                    both             both, or the one there is
func FieldRule(rule string, own, in, both reflect.Value) reflect.Value {
	first := func(a, b reflect.Value) reflect.Value {
		if a.IsZero() {
			return b
		}
		return a
	}
	switch rule {
	case "own":
		return own
	case "in":
		return in
	case "none":
		return reflect.Zero(own.Type())
	case "own|in":
		return first(own, in)
	case "in|own":
		return first(in, own)
	case "own+in":
		return reflect.AppendSlice(own, in)
	case "in+own":
		return reflect.AppendSlice(in, own)
	case "max":
		if own.Int() > in.Int() {
			return own
		}
		return in
	case "both":
		if own.IsZero() || in.IsZero() {
			return first(own, in)
		}
		return both
	}
	panic("testkit.FieldRule: no rule " + rule)
}

// SameFields names each field in which the structs that got and want point to differ.
func SameFields(t testing.TB, got, want any) {
	t.Helper()
	for f := range reflect.TypeOf(got).Elem().Fields() {
		g, w := Field(got, f.Name), Field(want, f.Name)
		if !reflect.DeepEqual(g.Interface(), w.Interface()) {
			t.Errorf("%s = %+v, want %+v", f.Name, reflect.Indirect(g), reflect.Indirect(w))
		}
	}
}
