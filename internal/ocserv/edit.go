package ocserv

import (
	"fmt"
	"sort"
	"strings"
)

type field struct{ scope, key string }
type span struct {
	start, end int
	value      string
}

func fields(src string) map[field][]span {
	out := make(map[field][]span)
	offset := 0
	scope := ""
	for line := range strings.SplitAfterSeq(src, "\n") {
		start := offset
		offset += len(line)
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "[") {
			scope = strings.TrimSpace(strings.Trim(strings.SplitN(trim, "#", 2)[0], " []\t"))
			continue
		}
		k, raw, ok := strings.Cut(line, "=")
		key := strings.TrimSpace(k)
		if !ok || key == "" || strings.ContainsAny(key, "#; \t") {
			continue
		}
		raw, _, _ = strings.Cut(raw, "#")
		v := strings.TrimSpace(raw)
		start += len(k) + 1 + len(raw) - len(strings.TrimLeft(raw, " \t"))
		if len(v) >= 2 && (v[0] == '"' || v[0] == 39) && v[len(v)-1] == v[0] {
			start++
			v = v[1 : len(v)-1]
		}
		f := field{scope, key}
		out[f] = append(out[f], span{start, start + len(v), v})
	}
	return out
}
func OptionalValue(src []byte, scope, key string) (string, bool, error) {
	vs := fields(string(src))[field{scope, key}]
	switch len(vs) {
	case 0:
		return "", false, nil
	case 1:
		return vs[0].value, true, nil
	}
	return "", false, fmt.Errorf("ambiguous %s", key)
}
func Value(src []byte, scope, key string) (string, error) {
	vs := fields(string(src))[field{scope, key}]
	if len(vs) != 1 {
		return "", fmt.Errorf("missing or ambiguous %s", key)
	}
	return vs[0].value, nil
}
func Edit(src []byte, scope, key, value string) ([]byte, error) {
	vs := fields(string(src))[field{scope, key}]
	if len(vs) != 1 || value == "" || strings.ContainsAny(value+vs[0].value, "\r\n\x00#;\"'\\") || vs[0].value == "" {
		return nil, fmt.Errorf("unsafe or ambiguous field %s", key)
	}
	x := vs[0]
	return []byte(string(src[:x.start]) + value + string(src[x.end:])), nil
}

// Merge only reverses the scalar edits that Edit can produce.
func Merge(base, applied, current []byte) ([]byte, []string, error) {
	b, a := fields(string(base)), fields(string(applied))
	out := current
	var conflicts []string
	for f, vs := range b {
		after := a[f]
		if len(vs) != len(after) {
			return nil, nil, fmt.Errorf("unsupported structural edit")
		}
		for j, v := range vs {
			if v.value == after[j].value {
				continue
			}
			if len(vs) != 1 {
				return nil, nil, fmt.Errorf("ambiguous edit")
			}
			now, e := Value(out, f.scope, f.key)
			if e != nil || now != v.value && now != after[j].value {
				conflicts = append(conflicts, f.key)
				continue
			}
			if now == after[j].value {
				out, e = Edit(out, f.scope, f.key, v.value)
				if e != nil {
					return nil, nil, e
				}
			}
		}
	}
	sort.Strings(conflicts)
	return out, conflicts, nil
}
