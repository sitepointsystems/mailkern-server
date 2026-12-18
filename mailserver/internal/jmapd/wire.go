package jmapd

import (
	"strconv"
	"strings"
)

// checkDepth reports whether the arrays and objects in data nest at most max deep. It runs before the decoder, so
// a request nested a million deep costs one pass over its bytes and nothing more; data need not be valid JSON.
func checkDepth(data []byte, max int) bool {
	depth := 0
	inString, escaped := false, false
	for _, c := range data {
		switch {
		case inString:
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
		case c == '"':
			inString = true
		case c == '[' || c == '{':
			depth++
			if depth > max {
				return false
			}
		case c == ']' || c == '}':
			depth--
		}
	}
	return true
}

// maxPointer is the longest result-reference path taken.
const maxPointer = 4096

// evalPointer applies a result reference's path (RFC 8620, 3.7): a JSON Pointer (RFC 6901) where "*" on an array
// applies the rest of the path to every item, and an item's result that is itself an array is added item by item.
// v is decoded JSON (maps, slices, strings, numbers, booleans, nil).
func evalPointer(v any, path string) (any, bool) {
	if path == "" {
		return v, true
	}
	if path[0] != '/' || len(path) > maxPointer {
		return nil, false
	}
	toks := strings.Split(path[1:], "/")
	for i, t := range toks {
		u, ok := unescapeToken(t)
		if !ok {
			return nil, false
		}
		toks[i] = u
	}
	return walk(v, toks)
}

func unescapeToken(t string) (string, bool) {
	if !strings.Contains(t, "~") {
		return t, true
	}
	var b strings.Builder
	for i := 0; i < len(t); i++ {
		if t[i] != '~' {
			b.WriteByte(t[i])
			continue
		}
		if i+1 >= len(t) || t[i+1] != '0' && t[i+1] != '1' {
			return "", false
		}
		if t[i+1] == '0' {
			b.WriteByte('~')
		} else {
			b.WriteByte('/')
		}
		i++
	}
	return b.String(), true
}

func walk(v any, toks []string) (any, bool) {
	for i, t := range toks {
		switch x := v.(type) {
		case map[string]any:
			next, ok := x[t]
			if !ok {
				return nil, false
			}
			v = next
		case []any:
			if t == "*" {
				out := []any{}
				for _, item := range x {
					r, ok := walk(item, toks[i+1:])
					if !ok {
						return nil, false
					}
					if arr, isArr := r.([]any); isArr {
						out = append(out, arr...)
					} else {
						out = append(out, r)
					}
				}
				return out, true
			}
			n, ok := arrayIndex(t, len(x))
			if !ok {
				return nil, false
			}
			v = x[n]
		default:
			return nil, false
		}
	}
	return v, true
}

// arrayIndex reads an RFC 6901 array index: "0" or digits without a leading zero, inside the array.
func arrayIndex(t string, n int) (int, bool) {
	if t == "" || len(t) > 1 && t[0] == '0' || len(t) > 9 {
		return 0, false
	}
	i, err := strconv.Atoi(t)
	if err != nil || i < 0 || i >= n || t[0] == '+' || t[0] == '-' {
		return 0, false
	}
	return i, true
}
