// Package jsoncheck validates JSON before decoding can discard ambiguous data.
package jsoncheck

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// UniqueKeys consumes one JSON document and rejects repeated keys within an object.
// A positive maxDepth adds a caller-specific nesting limit.
// Only the named root fields are matched case-insensitively, as in a Go struct.
func UniqueKeys(decoder *json.Decoder, maxDepth int, foldedRootFields ...string) error {
	var walk func(int) error
	walk = func(depth int) error {
		if maxDepth > 0 && depth > maxDepth {
			return fmt.Errorf("JSON nesting exceeds %d", maxDepth)
		}
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		delim, ok := token.(json.Delim)
		if !ok {
			return nil
		}
		seen := map[string]bool{}
		for decoder.More() {
			if delim == '{' {
				key, err := decoder.Token()
				if err != nil {
					return err
				}
				name, ok := key.(string)
				if !ok {
					return errors.New("invalid object key")
				}
				if depth == 0 {
					for _, field := range foldedRootFields {
						if strings.EqualFold(name, field) {
							name = field
							break
						}
					}
				}
				if seen[name] {
					return fmt.Errorf("duplicate key %q", name)
				}
				seen[name] = true
			}
			if err := walk(depth + 1); err != nil {
				return err
			}
		}
		_, err = decoder.Token()
		return err
	}
	if err := walk(0); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errors.New("expected exactly one JSON document")
	}
	return nil
}
