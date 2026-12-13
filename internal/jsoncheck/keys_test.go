package jsoncheck

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestUniqueKeysFoldsOnlyNamedRootFields(t *testing.T) {
	for _, test := range []struct {
		document string
		valid    bool
	}{
		{`{"ITEMS":[],"iTeM\u017f":[]}`, false},
		{`{"ITEMS":[{"items":1,"Items":2}],"key":1,"Key":2}`, true},
		{`{"items":[{"id":1,"\u0069d":2}]}`, false},
		{`{"items":[{"id":1},{"id":2}]}`, true},
		{`{"items":[]} {}`, false},
	} {
		decoder := json.NewDecoder(strings.NewReader(test.document))
		if err := UniqueKeys(decoder, 8, "items"); (err == nil) != test.valid {
			t.Errorf("document %s: valid = %t, error = %v", test.document, test.valid, err)
		}
	}
}

func TestUniqueKeysKeepsDecoderAndDepthSettings(t *testing.T) {
	document := `{"items":0,"Items":` + strings.Repeat("[", 8) + "1e500" + strings.Repeat("]", 8) + "}"
	for _, depth := range []int{0, 9} {
		decoder := json.NewDecoder(strings.NewReader(document))
		decoder.UseNumber()
		if err := UniqueKeys(decoder, depth); err != nil {
			t.Errorf("maxDepth %d: %v", depth, err)
		}
	}
	decoder := json.NewDecoder(strings.NewReader(document))
	decoder.UseNumber()
	if err := UniqueKeys(decoder, 8); err == nil || !strings.Contains(err.Error(), "nesting exceeds 8") {
		t.Errorf("expected a nesting error, got %v", err)
	}
}
