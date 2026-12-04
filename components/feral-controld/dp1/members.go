package dp1

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"sync"
	"unicode/utf8"
)

// Member-name scanning, in one pass over a document's bytes
// (feral-file/feral-file#3597, step 3).
//
// Two checks need every member name of a document and nothing else: the
// refusal of a repeated member (duplicates.go) and the search for a member
// whose name differs only in case from a typed field (exactkeys.go). Each
// used to decode the document to find them: a token stream that allocates
// every name and value, and a map-of-raw-messages walk that re-encodes. On a
// 9 MB, 10,000-item playlist an FF1 spent 0.94 s in the conformance check and
// 0.61 s in the typed decode, most of it in those walks and the allocation
// they cause. scanMembers reads the names where they lie.

// scanMembers walks a JSON document and calls visit with each object member
// name, unescaped, in document order. It reports whether any object names a
// member twice (after unescaping, as encoding/json compares them). visit may
// be nil. The name slice is only valid during the call.
//
// The document must be valid JSON: ok is false, and nothing else is promised,
// when json.Valid rejects it. Callers treat that as the decode that follows
// does, by refusing the document.
func scanMembers(raw []byte, visit func(name []byte)) (repeated, ok bool) {
	if !json.Valid(raw) {
		return false, false
	}
	// One entry per open container. names is nil for an array. Entries are
	// reused across siblings, so a 10,000-item list allocates a handful of
	// name slices, not ten thousand maps.
	// An object's names are kept in a short list, compared one by one, until
	// it has setThreshold of them; then in a set. The list keeps the common
	// case (a few members per object) free of map allocation; the set keeps a
	// wide object (thousands of extension members) linear. Without it, 40,000
	// members took 11 s (PR #546 review).
	const setThreshold = 32
	type level struct {
		object bool
		names  [][]byte
		set    map[string]struct{}
	}
	var stack []level
	depth := 0
	push := func(object bool) {
		if depth == len(stack) {
			stack = append(stack, level{})
		}
		stack[depth].object = object
		stack[depth].names = stack[depth].names[:0]
		stack[depth].set = nil
		depth++
	}
	// expectName: the next string in the current object is a member name.
	expectName := false
	for i := 0; i < len(raw); i++ {
		switch c := raw[i]; c {
		case ' ', '\t', '\n', '\r', ':':
		case '{':
			push(true)
			expectName = true
		case '[':
			push(false)
			expectName = false
		case '}', ']':
			depth--
			expectName = false
		case ',':
			expectName = depth > 0 && stack[depth-1].object
		case '"':
			end := stringEnd(raw, i)
			if expectName {
				name := memberName(raw[i+1 : end])
				current := &stack[depth-1]
				switch {
				case current.set != nil:
					if _, seen := current.set[string(name)]; seen {
						repeated = true
					}
					current.set[string(name)] = struct{}{}
				case len(current.names) < setThreshold:
					for _, seen := range current.names {
						if bytes.Equal(seen, name) {
							repeated = true
						}
					}
					current.names = append(current.names, name)
				default:
					current.set = make(map[string]struct{}, 2*setThreshold)
					for _, seen := range current.names {
						current.set[string(seen)] = struct{}{}
					}
					if _, seen := current.set[string(name)]; seen {
						repeated = true
					}
					current.set[string(name)] = struct{}{}
				}
				if visit != nil {
					visit(name)
				}
				expectName = false
			}
			i = end
		default:
			// A number or literal: nothing in it can look like structure.
		}
	}
	return repeated, true
}

// stringEnd returns the index of the quote that closes the string opening at
// raw[start]. The document is valid JSON, so there is one.
func stringEnd(raw []byte, start int) int {
	for i := start + 1; i < len(raw); i++ {
		switch raw[i] {
		case '\\':
			i++
		case '"':
			return i
		}
	}
	return len(raw) - 1
}

// memberName returns a member name as encoding/json would decode it. Most
// names are plain: no escape and valid UTF-8, so the bytes between the quotes
// are the name. The rest go through the decoder, which resolves escapes
// ("a" is "a") and replaces invalid UTF-8, so names it would treat as
// equal compare equal here.
func memberName(quoted []byte) []byte {
	if bytes.IndexByte(quoted, '\\') < 0 && utf8.Valid(quoted) {
		return quoted
	}
	var name string
	literal := make([]byte, 0, len(quoted)+2)
	literal = append(append(append(literal, '"'), quoted...), '"')
	if json.Unmarshal(literal, &name) != nil {
		return quoted
	}
	return []byte(name)
}

// fieldNames is every wire member name the typed decode of one type knows, at
// any depth, and the same names lower-cased.
type fieldNames struct {
	exact map[string]bool
	lower map[string]bool
	// ambiguous: two fields of the tree differ only in case, so a name that
	// is exact for one could be a variant of the other. No shortcut then.
	ambiguous bool
}

var fieldNamesByType sync.Map // reflect.Type -> *fieldNames

func fieldNamesOf(t reflect.Type) *fieldNames {
	if cached, ok := fieldNamesByType.Load(t); ok {
		return cached.(*fieldNames)
	}
	names := &fieldNames{exact: map[string]bool{}, lower: map[string]bool{}}
	seen := map[reflect.Type]bool{}
	var walk func(reflect.Type)
	walk = func(t reflect.Type) {
		for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array {
			t = t.Elem()
		}
		if t.Kind() != reflect.Struct || t == rawMessageType || seen[t] {
			return
		}
		seen[t] = true
		for name, ft := range jsonFields(t) {
			folded := strings.ToLower(name)
			if names.lower[folded] && !names.exact[name] {
				names.ambiguous = true
			}
			names.exact[name] = true
			names.lower[folded] = true
			walk(ft)
		}
	}
	walk(t)
	fieldNamesByType.Store(t, names)
	return names
}

// mayHoldCaseVariant reports whether data could contain a member that
// stripCaseVariants removes for t: a name that is not a field's exact name but
// equals one ignoring case. It looks at every member name in the document,
// wherever it sits, so it can say yes for a document stripCaseVariants then
// leaves alone (a variant inside a raw or map field), never no for one it
// would change. Invalid JSON says yes: the slow path decides.
func mayHoldCaseVariant(data []byte, t reflect.Type) bool {
	names := fieldNamesOf(t)
	if names.ambiguous {
		return true
	}
	variant := false
	_, ok := scanMembers(data, func(name []byte) {
		if variant || names.exact[string(name)] {
			return
		}
		// strings.EqualFold, which stripCaseVariants uses, also folds a few
		// non-ASCII letters onto ASCII ones (the Kelvin sign onto k). A name
		// with any non-ASCII byte takes the slow path rather than risk a miss.
		for _, c := range name {
			if c >= utf8.RuneSelf {
				variant = true
				return
			}
		}
		if names.lower[strings.ToLower(string(name))] {
			variant = true
		}
	})
	return variant || !ok
}
