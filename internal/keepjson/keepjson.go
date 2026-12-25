// Package keepjson lets a program save a file that a newer one wrote without
// losing the fields it does not know (DECISIONS I-2705). Decode returns them
// beside the value, Encode puts them back.
package keepjson

import (
	"bytes"
	"encoding/json"
	"io"
	"reflect"
	"strings"
)

// Extra holds what a value had no field for, nil when there was nothing.
type Extra struct {
	fields map[string]json.RawMessage
	kids   map[string]*Extra // by field name, or by an element's key
}

// Decode reads raw into the pointer v. A file with no unknown field, which is
// each file while versions do not go back, costs what json.Unmarshal does.
func Decode(raw []byte, v any) (*Extra, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(v) == nil {
		if _, err := d.Token(); err == io.EOF {
			return nil, nil
		}
	}
	reflect.ValueOf(v).Elem().SetZero()
	if err := json.Unmarshal(raw, v); err != nil {
		return nil, err
	}
	return unknown(raw, reflect.TypeOf(v)), nil
}

// Encode writes v with the fields that e holds. What v no longer has, such as
// a deleted element of a list, takes its unknown fields with it.
func Encode(v any, e *Extra) ([]byte, error) {
	out, err := json.Marshal(v)
	if err != nil || e == nil {
		return out, err
	}
	return e.merge(out), nil
}

// EncodeIndent is Encode for a file that people read.
func EncodeIndent(v any, e *Extra) ([]byte, error) {
	out, err := Encode(v, e)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	if err := json.Indent(&b, out, "", "  "); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

var unmarshaler = reflect.TypeFor[json.Unmarshaler]()

func unknown(raw []byte, t reflect.Type) *Extra {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if reflect.PointerTo(t).Implements(unmarshaler) {
		return nil // it reads itself, and may keep what we would call unknown
	}
	e := &Extra{fields: map[string]json.RawMessage{}, kids: map[string]*Extra{}}
	switch t.Kind() {
	case reflect.Struct:
		var m map[string]json.RawMessage
		if json.Unmarshal(raw, &m) != nil {
			return nil
		}
		known := map[string]reflect.Type{}
		structFields(t, known)
		for name, r := range m {
			if ft := field(known, name); ft == nil {
				e.fields[name] = r
			} else if kid := unknown(r, ft); kid != nil {
				e.kids[name] = kid
			}
		}
	case reflect.Map:
		var m map[string]json.RawMessage
		if json.Unmarshal(raw, &m) != nil {
			return nil
		}
		for name, r := range m {
			if kid := unknown(r, t.Elem()); kid != nil {
				e.kids[name] = kid
			}
		}
	case reflect.Slice, reflect.Array:
		var list []json.RawMessage
		if t.Elem().Kind() == reflect.Uint8 || json.Unmarshal(raw, &list) != nil {
			return nil
		}
		for _, r := range list {
			if kid := unknown(r, t.Elem()); kid != nil {
				// As this program will write the element, so that Encode finds
				// one that has no id by its content.
				v := reflect.New(t.Elem())
				if json.Unmarshal(r, v.Interface()) != nil {
					continue
				}
				if own, err := json.Marshal(v.Interface()); err == nil {
					e.kids[elementKey(own)] = kid
				}
			}
		}
	}
	if len(e.fields)+len(e.kids) == 0 {
		return nil
	}
	return e
}

func structFields(t reflect.Type, out map[string]reflect.Type) {
	for i := range t.NumField() {
		f := t.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "-" {
			continue
		}
		if f.Anonymous && name == "" {
			ft := f.Type
			if ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			if ft.Kind() == reflect.Struct {
				structFields(ft, out)
				continue
			}
		}
		if name == "" {
			name = f.Name
		}
		out[name] = f.Type
	}
}

// field finds a name as encoding/json does: as it stands, then in any case.
func field(known map[string]reflect.Type, name string) reflect.Type {
	if t, ok := known[name]; ok {
		return t
	}
	for k, t := range known {
		if strings.EqualFold(k, name) {
			return t
		}
	}
	return nil
}

// elementKey tells the elements of a list apart: by id, or by all they say.
func elementKey(own []byte) string {
	var x struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(own, &x) == nil && x.ID != "" {
		return "id " + x.ID
	}
	return "is " + string(own)
}

func (e *Extra) merge(out []byte) []byte {
	var list []json.RawMessage
	if json.Unmarshal(out, &list) == nil && list != nil {
		for i, r := range list {
			if kid := e.kids[elementKey(r)]; kid != nil {
				list[i] = kid.merge(r)
			}
		}
		return marshal(list, out)
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(out, &m) != nil || m == nil {
		return out
	}
	for name, kid := range e.kids {
		if r, ok := m[name]; ok {
			m[name] = kid.merge(r)
		}
	}
	for name, r := range e.fields {
		if _, ok := m[name]; !ok {
			m[name] = r
		}
	}
	return marshal(m, out)
}

func marshal(v any, otherwise []byte) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return otherwise
	}
	return b
}
