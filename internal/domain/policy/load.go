package policy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
)

// Load reads and validates a policy file, returning the policy and its version.
func Load(path string) (Policy, string, error) {
	if path == "" {
		p := Default()
		v, err := Version(p)
		return p, v, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return Policy{}, "", fmt.Errorf("read policy: %w", err)
	}
	return Parse(raw)
}

// Parse strict-decodes and validates policy JSON bytes.
func Parse(raw []byte) (Policy, string, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var p Policy
	if err := dec.Decode(&p); err != nil {
		return Policy{}, "", fmt.Errorf("parse policy: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return Policy{}, "", fmt.Errorf("parse policy: trailing data after JSON object")
	}
	if err := Validate(p); err != nil {
		return Policy{}, "", err
	}
	v, err := Version(p)
	if err != nil {
		return Policy{}, "", err
	}
	return p, v, nil
}
