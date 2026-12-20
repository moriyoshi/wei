package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"sort"

	"go.starlark.net/starlark"
)

// toStarlark converts a decoded JSON value (nil, bool, float64, json.Number,
// string, []any, map[string]any) into a Starlark value. Integral numbers
// become ints.
func toStarlark(v any) (starlark.Value, error) {
	switch x := v.(type) {
	case nil:
		return starlark.None, nil
	case bool:
		return starlark.Bool(x), nil
	case string:
		return starlark.String(x), nil
	case int:
		return starlark.MakeInt(x), nil
	case int64:
		return starlark.MakeInt64(x), nil
	case float64:
		if x == math.Trunc(x) && math.Abs(x) < 1<<53 {
			return starlark.MakeInt64(int64(x)), nil
		}
		return starlark.Float(x), nil
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return starlark.MakeInt64(i), nil
		}
		f, err := x.Float64()
		return starlark.Float(f), err
	case []any:
		out := make([]starlark.Value, len(x))
		for i, e := range x {
			s, err := toStarlark(e)
			if err != nil {
				return nil, err
			}
			out[i] = s
		}
		return starlark.NewList(out), nil
	case map[string]any:
		d := starlark.NewDict(len(x))
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			s, err := toStarlark(x[k])
			if err != nil {
				return nil, err
			}
			if err := d.SetKey(starlark.String(k), s); err != nil {
				return nil, err
			}
		}
		return d, nil
	}
	return nil, fmt.Errorf("cannot convert %T to a Starlark value", v)
}

// goToStarlark converts any JSON-marshalable Go value.
func goToStarlark(v any) (starlark.Value, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return jsonToStarlark(b)
}

func jsonToStarlark(b []byte) (starlark.Value, error) {
	dec := json.NewDecoder(bytesReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return toStarlark(v)
}

// fromStarlark converts a Starlark value to something encoding/json can
// marshal. Dict keys must be strings.
func fromStarlark(v starlark.Value) (any, error) {
	switch x := v.(type) {
	case starlark.NoneType:
		return nil, nil
	case starlark.Bool:
		return bool(x), nil
	case starlark.String:
		return string(x), nil
	case starlark.Int:
		if i, ok := x.Int64(); ok {
			return i, nil
		}
		return nil, fmt.Errorf("integer %s is too large", x)
	case starlark.Float:
		return float64(x), nil
	case starlark.Bytes:
		return string(x), nil
	case *starlark.List:
		out := make([]any, 0, x.Len())
		for i := 0; i < x.Len(); i++ {
			e, err := fromStarlark(x.Index(i))
			if err != nil {
				return nil, err
			}
			out = append(out, e)
		}
		return out, nil
	case starlark.Tuple:
		out := make([]any, 0, len(x))
		for _, el := range x {
			e, err := fromStarlark(el)
			if err != nil {
				return nil, err
			}
			out = append(out, e)
		}
		return out, nil
	case *starlark.Dict:
		out := make(map[string]any, x.Len())
		for _, it := range x.Items() {
			k, ok := it[0].(starlark.String)
			if !ok {
				return nil, fmt.Errorf("dict key %s is not a string", it[0])
			}
			e, err := fromStarlark(it[1])
			if err != nil {
				return nil, err
			}
			out[string(k)] = e
		}
		return out, nil
	}
	return nil, fmt.Errorf("cannot convert %s to JSON", v.Type())
}

// dictOf builds a Starlark dict from ordered key/value pairs.
func dictOf(kv ...any) *starlark.Dict {
	d := starlark.NewDict(len(kv) / 2)
	for i := 0; i+1 < len(kv); i += 2 {
		v, err := toStarlark(kv[i+1])
		if err != nil {
			v = starlark.String(fmt.Sprint(kv[i+1]))
		}
		_ = d.SetKey(starlark.String(kv[i].(string)), v)
	}
	return d
}

// dictGet returns d[key] as a Go value (nil when absent).
func dictGet(d *starlark.Dict, key string) any {
	v, ok, _ := d.Get(starlark.String(key))
	if !ok {
		return nil
	}
	g, _ := fromStarlark(v)
	return g
}

func dictString(d *starlark.Dict, key string) string {
	s, _ := dictGet(d, key).(string)
	return s
}

func bytesReader(b []byte) *bytes.Reader { return bytes.NewReader(b) }

// number is a seconds-like argument that accepts an int or a float, which
// starlark.UnpackArgs does not do for a plain float.
type number float64

// Unpack implements starlark.Unpacker.
func (n *number) Unpack(v starlark.Value) error {
	f, ok := starlark.AsFloat(v)
	if !ok {
		return fmt.Errorf("got %s, want a number", v.Type())
	}
	*n = number(f)
	return nil
}
