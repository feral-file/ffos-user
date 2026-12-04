package dp1

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand"
	"reflect"
	"strings"
	"testing"
	"time"
)

// hasRepeatedMemberReference is the token-stream implementation scanMembers
// replaced (feral-file#3597 step 3), kept as the oracle: for every valid
// document the two must agree.
func hasRepeatedMemberReference(raw []byte) bool {
	type level struct {
		names     map[string]bool // nil for an array
		awaitName bool
	}
	var stack []level
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	valueDone := func() {
		if n := len(stack); n > 0 && stack[n-1].names != nil {
			stack[n-1].awaitName = true
		}
	}
	for {
		token, err := dec.Token()
		if err != nil {
			return false
		}
		switch t := token.(type) {
		case json.Delim:
			switch t {
			case '{':
				stack = append(stack, level{names: map[string]bool{}, awaitName: true})
			case '[':
				stack = append(stack, level{})
			default:
				stack = stack[:len(stack)-1]
				valueDone()
			}
		default:
			if n := len(stack); n > 0 && stack[n-1].awaitName {
				name, _ := t.(string)
				if stack[n-1].names[name] {
					return true
				}
				stack[n-1].names[name] = true
				stack[n-1].awaitName = false
				continue
			}
			valueDone()
		}
	}
}

func TestScanMembersRepeats(t *testing.T) {
	for _, tc := range []struct {
		name string
		doc  string
		want bool
	}{
		{"none", `{"a":1,"b":{"a":2},"c":[{"a":3},{"a":4}]}`, false},
		{"top level", `{"a":1,"a":2}`, true},
		{"nested object", `{"x":{"a":1,"b":2,"a":3}}`, true},
		{"inside a list", `{"items":[{"id":"1"},{"id":"2","id":"3"}]}`, true},
		{"same name in sibling objects is not a repeat", `[{"a":1},{"a":1}]`, false},
		{"same name at different depths is not a repeat", `{"a":{"a":{"a":1}}}`, false},
		{"escaped name equals the plain one", `{"a":1,"a":2}`, true},
		{"escaped quote in a name", `{"a\"b":1,"a\"b":2}`, true},
		{"a value that looks like a name", `{"a":"a","b":"a"}`, false},
		{"structure characters inside strings", `{"a":"{\"a\":1,\"a\":2}","b":"],}"}`, false},
		{"case differs", `{"a":1,"A":2}`, false},
		{"empty names", `{"":1,"":2}`, true},
		{"numbers and literals", `{"a":-1.5e10,"b":true,"c":null,"d":false,"a":0}`, true},
		{"whitespace everywhere", " {\n\t\"a\" : 1 ,\r\n \"a\" : 2 } ", true},
		{"invalid UTF-8 names decode to the same replacement", "{\"\xff\":1,\"\xfe\":2}", true},
		{"scalar document", `"a"`, false},
		{"empty containers", `{"a":{},"b":[],"c":[{}]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := scanMembers([]byte(tc.doc), nil)
			if !ok {
				t.Fatalf("valid JSON reported invalid")
			}
			if reference := hasRepeatedMemberReference([]byte(tc.doc)); reference != tc.want {
				t.Fatalf("the reference disagrees with this case: %v", reference)
			}
			if got != tc.want {
				t.Fatalf("repeated = %v, want %v", got, tc.want)
			}
		})
	}
	for _, invalid := range []string{``, `{`, `{"a":1,}`, `{"a":1}{"a":2}`, `{"a" 1}`, `[1,2`} {
		if repeated, ok := scanMembers([]byte(invalid), nil); ok || repeated {
			t.Fatalf("invalid JSON %q: repeated=%v ok=%v", invalid, repeated, ok)
		}
		if hasRepeatedMember([]byte(invalid)) {
			t.Fatalf("invalid JSON %q reported a repeat", invalid)
		}
	}
}

// randomDocument builds JSON with repeats, escapes and awkward strings, from a
// seeded source so a failure reproduces.
func randomDocument(r *rand.Rand, depth int) string {
	names := []string{"a", "b", "id", "items", `a`, `a\"`, "A", "", "source", `b`, "é", `é`}
	scalar := func() string {
		switch r.Intn(6) {
		case 0:
			return fmt.Sprint(r.Intn(1000) - 500)
		case 1:
			return `"` + names[r.Intn(len(names))] + `"`
		case 2:
			return `"{\"a\":1,\"a\":2}],"`
		case 3:
			return "true"
		case 4:
			return "null"
		default:
			return "1.5e3"
		}
	}
	if depth == 0 {
		return scalar()
	}
	var b strings.Builder
	switch r.Intn(3) {
	case 0:
		b.WriteString("{")
		for i, n := 0, r.Intn(5); i < n; i++ {
			if i > 0 {
				b.WriteString(",")
			}
			b.WriteString(`"` + names[r.Intn(len(names))] + `":` + randomDocument(r, depth-1))
		}
		b.WriteString("}")
	case 1:
		b.WriteString("[")
		for i, n := 0, r.Intn(4); i < n; i++ {
			if i > 0 {
				b.WriteString(",")
			}
			b.WriteString(randomDocument(r, depth-1))
		}
		b.WriteString("]")
	default:
		b.WriteString(scalar())
	}
	return b.String()
}

// Twenty thousand generated documents: the scanner and the token-stream
// reference agree on every one, and the names it visits are the names the
// decoder sees.
func TestScanMembersAgreesWithTheDecoder(t *testing.T) {
	r := rand.New(rand.NewSource(3597)) //nolint:gosec // G404: a seeded generator makes a failure reproduce.
	repeats := 0
	for i := 0; i < 20000; i++ {
		doc := []byte(randomDocument(r, 4))
		if !json.Valid(doc) {
			t.Fatalf("generator produced invalid JSON: %s", doc)
		}
		var visited []string
		got, ok := scanMembers(doc, func(name []byte) { visited = append(visited, string(name)) })
		want := hasRepeatedMemberReference(doc)
		if !ok || got != want {
			t.Fatalf("document %d: repeated=%v ok=%v, reference %v: %s", i, got, ok, want, doc)
		}
		if want {
			repeats++
		}
		if names := decoderNames(doc); !reflect.DeepEqual(visited, names) {
			t.Fatalf("document %d: visited %q, decoder names %q: %s", i, visited, names, doc)
		}
	}
	if repeats < 1000 || repeats > 19000 {
		t.Fatalf("the generator should exercise both answers; repeats = %d of 20000", repeats)
	}
}

// decoderNames lists every member name in document order, as encoding/json
// decodes them.
func decoderNames(raw []byte) []string {
	var names []string
	type level struct{ object, awaitName bool }
	var stack []level
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	valueDone := func() {
		if n := len(stack); n > 0 && stack[n-1].object {
			stack[n-1].awaitName = true
		}
	}
	for {
		token, err := dec.Token()
		if err != nil {
			return names
		}
		if delim, ok := token.(json.Delim); ok {
			switch delim {
			case '{':
				stack = append(stack, level{object: true, awaitName: true})
			case '[':
				stack = append(stack, level{})
			default:
				stack = stack[:len(stack)-1]
				valueDone()
			}
			continue
		}
		if n := len(stack); n > 0 && stack[n-1].awaitName {
			names = append(names, token.(string))
			stack[n-1].awaitName = false
			continue
		}
		valueDone()
	}
}

// The shortcut in stripCaseVariants may only say "nothing to strip" when that
// is true: whenever mayHoldCaseVariant says no, the full walk changes nothing.
func TestMayHoldCaseVariantNeverMissesOne(t *testing.T) {
	playlistType := reflect.TypeOf(playlistJSON{})
	if fieldNamesOf(playlistType).ambiguous {
		t.Fatal("two playlist fields differ only in case: the shortcut is off for every document")
	}
	for _, tc := range []struct {
		name string
		doc  string
		may  bool
	}{
		{"exact names only", `{"title":"t","items":[{"id":"1","source":"https://e.org/a","title":"w"}]}`, false},
		{"unknown names only", `{"title":"t","vendor":{"anything":1},"items":[]}`, false},
		{"a top-level variant", `{"Title":"t","items":[]}`, true},
		{"a variant inside an item", `{"title":"t","items":[{"SOURCE":"x","source":"https://e.org/a"}]}`, true},
		{"a variant spelled with an escape", `{"Title":"t","items":[]}`, true},
		{"a non-ASCII name takes the slow path", `{"titKe":"t","items":[]}`, true},
		{"invalid JSON takes the slow path", `{"title":`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := mayHoldCaseVariant([]byte(tc.doc), playlistType); got != tc.may {
				t.Fatalf("mayHoldCaseVariant = %v, want %v", got, tc.may)
			}
		})
	}
	// Generated documents over the playlist's own field names in mixed case.
	r := rand.New(rand.NewSource(3597)) //nolint:gosec // G404: a seeded generator makes a failure reproduce.
	words := []string{"title", "Title", "items", "ITEMS", "id", "Id", "source", "Source", "duration", "vendor", "x"}
	skipped := 0
	for i := 0; i < 5000; i++ {
		var item, top strings.Builder
		for j, n := 0, 1+r.Intn(3); j < n; j++ {
			if j > 0 {
				item.WriteString(",")
			}
			fmt.Fprintf(&item, `"%s":"v%d"`, words[r.Intn(len(words))], j)
		}
		fmt.Fprintf(&top, `{"%s":"t","items":[{%s}]}`, words[r.Intn(2)], item.String())
		doc := []byte(top.String())
		if repeated, _ := scanMembers(doc, nil); repeated {
			continue // refused earlier; never reaches the typed decode
		}
		if mayHoldCaseVariant(doc, playlistType) {
			continue
		}
		skipped++
		if out, changed := stripValue(doc, playlistType); changed {
			t.Fatalf("the shortcut skipped a document the walk changes: %s -> %s", doc, out)
		}
	}
	if skipped == 0 {
		t.Fatal("no generated document took the shortcut")
	}
}

// A wide object stays linear: names move from the short list to a set
// (PR #546 review: 40,000 extension members took 11 s with the list alone).
func TestScanMembersWideObject(t *testing.T) {
	const members = 80000
	var b strings.Builder
	b.WriteString("{")
	for i := 0; i < members; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `"x-%d":%d`, i, i)
	}
	wide := b.String() + "}"
	start := time.Now()
	repeated, ok := scanMembers([]byte(wide), nil)
	elapsed := time.Since(start)
	if !ok || repeated {
		t.Fatalf("distinct members: repeated=%v ok=%v", repeated, ok)
	}
	// Linear work is a few milliseconds; the quadratic scan took 44 s here.
	if elapsed > 2*time.Second {
		t.Fatalf("80,000 members took %v", elapsed)
	}
	// A repeat past the switch to a set, and one of a name still in the list.
	if repeated, _ := scanMembers([]byte(b.String()+`,"x-79999":0}`), nil); !repeated {
		t.Fatal("a repeat found only in the set was missed")
	}
	if repeated, _ := scanMembers([]byte(b.String()+`,"x-3":0}`), nil); !repeated {
		t.Fatal("a repeat of an early name was missed after the switch")
	}
	// Sibling objects each start empty, list and set alike.
	if repeated, _ := scanMembers([]byte(`[`+wide+`,`+wide+`]`), nil); repeated {
		t.Fatal("two wide siblings with the same names are not a repeat")
	}
}
