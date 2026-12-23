package projection

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"slices"
)

// object is a JSON object with its fields in the order they came: what is left of an answer reads as it was built.
type object struct {
	fields []string
	values map[string]any
}

func newObject(size int) *object { return &object{values: make(map[string]any, size)} }

func (o *object) set(field string, v any) {
	if _, ok := o.values[field]; !ok {
		o.fields = append(o.fields, field)
	}
	o.values[field] = v
}

// readAnswer is the one JSON value raw holds: an object, a []any, or what the decoder's tokens are.
func readAnswer(raw []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	v, err := readValue(d)
	if err != nil {
		return nil, err
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errors.New("an answer of more than one JSON value")
	}
	return v, nil
}

// readParts is the object raw holds with its lists as the encoded entries they are of, and nil for another value.
func readParts(raw []byte) (*object, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return nil, err
	}
	o := newObject(8)
	for d.More() {
		field, err := d.Token()
		if err != nil {
			return nil, err
		}
		var part json.RawMessage
		if err := d.Decode(&part); err != nil {
			return nil, err
		}
		name, _ := field.(string)
		if part[0] == '[' {
			var rows []json.RawMessage
			if err := json.Unmarshal(part, &rows); err != nil {
				return nil, err
			}
			o.set(name, rows)
			continue
		}
		v, err := readAnswer(part)
		if err != nil {
			return nil, err
		}
		o.set(name, v)
	}
	if _, err := d.Token(); err != nil {
		return nil, err
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errors.New("an answer of more than one JSON value")
	}
	return o, nil
}

// equal reports whether a and b are written alike.
func equal(a, b any) bool {
	switch a := a.(type) {
	case []any:
		b, ok := b.([]any)
		return ok && slices.EqualFunc(a, b, equal)
	case *object:
		b, ok := b.(*object)
		return ok && slices.Equal(a.fields, b.fields) && !slices.ContainsFunc(a.fields, func(field string) bool { return !equal(a.values[field], b.values[field]) })
	default:
		switch b.(type) {
		case []any, *object:
			return false
		}
		return a == b
	}
}

// encoded is v as encoding/json writes it, with the line's end of was.
func encoded(v any, was []byte) ([]byte, error) {
	var out bytes.Buffer
	if err := writeAnswer(&out, v); err != nil {
		return nil, err
	}
	out.Write(was[len(bytes.TrimRight(was, "\n")):])
	return out.Bytes(), nil
}

func readValue(d *json.Decoder) (any, error) {
	token, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch token {
	case json.Delim('['):
		list := []any{}
		for d.More() {
			v, err := readValue(d)
			if err != nil {
				return nil, err
			}
			list = append(list, v)
		}
		_, err = d.Token()
		return list, err
	case json.Delim('{'):
		o := newObject(8)
		for d.More() {
			field, err := d.Token()
			if err != nil {
				return nil, err
			}
			v, err := readValue(d)
			if err != nil {
				return nil, err
			}
			name, _ := field.(string)
			o.set(name, v)
		}
		_, err = d.Token()
		return o, err
	}
	return token, nil
}

// writeAnswer writes v as encoding/json does.
func writeAnswer(out *bytes.Buffer, v any) error {
	switch v := v.(type) {
	case []any:
		out.WriteByte('[')
		for i, entry := range v {
			if i > 0 {
				out.WriteByte(',')
			}
			if err := writeAnswer(out, entry); err != nil {
				return err
			}
		}
		out.WriteByte(']')
	case *object:
		out.WriteByte('{')
		for i, field := range v.fields {
			if i > 0 {
				out.WriteByte(',')
			}
			if err := writeAnswer(out, field); err != nil {
				return err
			}
			out.WriteByte(':')
			if err := writeAnswer(out, v.values[field]); err != nil {
				return err
			}
		}
		out.WriteByte('}')
	case json.RawMessage:
		out.Write(v)
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			return err
		}
		out.Write(raw)
	}
	return nil
}
