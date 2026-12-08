package config

import (
	"fmt"
	"reflect"
	"sort"
	"strings"
)

// Difference is one configuration key whose value differs between two
// configurations, with both values rendered the way the file spells them.
type Difference struct {
	Key  string
	Have string
	Want string
}

// Diff lists the keys whose value in have differs from base, by their dotted
// YAML path (egress.mode, sandbox_defaults.agent_model.codex), in file order
// for struct fields and sorted within a map. `smith doctor` uses it to show
// which values of the operator's file are not the defaults of the installed
// version (ADR-0034 D5).
func Diff(have, base *Config) []Difference {
	var out []Difference
	diffValue("", reflect.ValueOf(*have), reflect.ValueOf(*base), &out)
	return out
}

func diffValue(key string, have, base reflect.Value, out *[]Difference) {
	switch have.Kind() {
	case reflect.Struct:
		t := have.Type()
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			name, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
			if !f.IsExported() || name == "" || name == "-" {
				continue
			}
			diffValue(joinKey(key, name), have.Field(i), base.Field(i), out)
		}
	case reflect.Map:
		keys := map[string]reflect.Value{}
		for _, m := range []reflect.Value{have, base} {
			for _, k := range m.MapKeys() {
				keys[k.String()] = k
			}
		}
		names := make([]string, 0, len(keys))
		for name := range keys {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			k := keys[name]
			h, b := have.MapIndex(k), base.MapIndex(k)
			switch {
			case h.IsValid() && b.IsValid():
				diffValue(joinKey(key, name), h, b, out)
			case h.IsValid():
				*out = append(*out, Difference{Key: joinKey(key, name), Have: render(h), Want: "unset"})
			default:
				*out = append(*out, Difference{Key: joinKey(key, name), Have: "unset", Want: render(b)})
			}
		}
	default:
		if !reflect.DeepEqual(have.Interface(), base.Interface()) {
			*out = append(*out, Difference{Key: key, Have: render(have), Want: render(base)})
		}
	}
}

func joinKey(prefix, name string) string {
	if prefix == "" {
		return name
	}
	return prefix + "." + name
}

// render spells a leaf value as the configuration file would.
func render(v reflect.Value) string {
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return "null"
		}
		return render(v.Elem())
	case reflect.String:
		if v.String() == "" {
			return `""`
		}
	case reflect.Slice:
		parts := make([]string, v.Len())
		for i := range parts {
			parts[i] = render(v.Index(i))
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case reflect.Struct:
		// A map entry that is a struct (image_refresh.components) whose
		// counterpart is missing.
		var fields []string
		t := v.Type()
		for i := 0; i < t.NumField(); i++ {
			name, _, _ := strings.Cut(t.Field(i).Tag.Get("yaml"), ",")
			if f := v.Field(i); !f.IsZero() {
				fields = append(fields, name+": "+render(f))
			}
		}
		return "{" + strings.Join(fields, ", ") + "}"
	}
	if s, ok := v.Interface().(fmt.Stringer); ok {
		return s.String()
	}
	return fmt.Sprint(v.Interface())
}
