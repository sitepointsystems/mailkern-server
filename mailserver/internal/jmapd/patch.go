package jmapd

import (
	"crypto/rand"
	"encoding/hex"
	"strings"
)

// maxPatchPaths is the most paths one PatchObject may change.
const maxPatchPaths = 1000

// applyPatch applies a PatchObject (RFC 8620, 5.3) to obj: each key is a JSON pointer (without its leading
// slash) to a property to set, or with null to remove. Every part of a path but the last must name an object that
// exists, a path never goes into an array, and no path may be a prefix of another.
func applyPatch(obj map[string]any, patch map[string]any) *setError {
	if len(patch) > maxPatchPaths {
		return &setError{Type: "invalidPatch", Description: "The patch changes too many paths."}
	}
	keys := sortedKeys(patch)
	for _, k := range keys {
		if k == "" {
			return &setError{Type: "invalidPatch", Description: "A patch path is empty."}
		}
		for i := 0; i < len(k); i++ {
			if _, both := patch[k[:i]]; k[i] == '/' && both {
				return &setError{Type: "invalidPatch", Description: "A property is patched whole and by path at once."}
			}
		}
	}
	for _, k := range keys {
		parts := strings.Split(k, "/")
		for i, p := range parts {
			if strings.Contains(strings.ReplaceAll(strings.ReplaceAll(p, "~0", ""), "~1", ""), "~") {
				return &setError{Type: "invalidPatch", Description: "A patch path is not a JSON pointer."}
			}
			parts[i] = strings.ReplaceAll(strings.ReplaceAll(p, "~1", "/"), "~0", "~")
		}
		at := obj
		for _, p := range parts[:len(parts)-1] {
			next, ok := at[p].(map[string]any)
			if !ok {
				return &setError{Type: "invalidPatch", Description: "A patch path goes through a value that is not an object.", Properties: []string{parts[0]}}
			}
			at = next
		}
		last := parts[len(parts)-1]
		if v := patch[k]; v == nil {
			delete(at, last)
		} else {
			at[last] = v
		}
	}
	return nil
}

// newUUID is a random UUID (version 4).
func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}
