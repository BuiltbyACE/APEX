package contracts

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
)

// Validator validates wire messages against the versioned JSON Schema files.
// Each schema is identified by its short name (the file name without .schema.json).
type Validator struct {
	byName map[string]*jsonschema.Resolved
	byID   map[string][]byte
}

// Load reads all v1 schemas from dir and resolves their cross-schema references.
func Load(dir string) (*Validator, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read schemas in %s: %w", dir, err)
	}
	v := &Validator{
		byName: map[string]*jsonschema.Resolved{},
		byID:   map[string][]byte{},
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".schema.json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, err
		}
		var probe struct {
			ID string `json:"$id"`
		}
		if err := json.Unmarshal(raw, &probe); err != nil || probe.ID == "" {
			return nil, fmt.Errorf("schema %s has no $id", entry.Name())
		}
		v.byID[probe.ID] = raw
	}

	loader := func(uri *url.URL) (*jsonschema.Schema, error) {
		raw, ok := v.byID[uri.String()]
		if !ok {
			return nil, fmt.Errorf("unknown schema reference %s", uri)
		}
		var s jsonschema.Schema
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, fmt.Errorf("parse schema %s: %w", uri, err)
		}
		return &s, nil
	}

	for name, raw := range v.byID {
		var s jsonschema.Schema
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, fmt.Errorf("parse %s: %w", name, err)
		}
		resolved, err := s.Resolve(&jsonschema.ResolveOptions{Loader: loader})
		if err != nil {
			return nil, fmt.Errorf("resolve %s: %w", name, err)
		}
		short := strings.TrimSuffix(filepath.Base(name), ".schema.json")
		v.byName[short] = resolved
	}
	return v, nil
}

// DefaultDir finds contracts/schemas/v1 by walking up from the working directory.
func DefaultDir() string {
	dir, err := os.Getwd()
	if err != nil {
		return ""
	}
	for {
		candidate := filepath.Join(dir, "contracts", "schemas", "v1")
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			return candidate
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// Names returns the loaded schema names.
func (v *Validator) Names() []string {
	out := make([]string, 0, len(v.byName))
	for name := range v.byName {
		out = append(out, name)
	}
	return out
}

// Validate validates a value against the named schema. Go structs are
// normalized through JSON so jsonschema-go always sees plain JSON values.
func (v *Validator) Validate(name string, value any) error {
	resolved, ok := v.byName[name]
	if !ok {
		return fmt.Errorf("unknown schema %q", name)
	}
	normalized, err := normalizeJSON(value)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if err := resolved.Validate(normalized); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

func normalizeJSON(value any) (any, error) {
	switch value.(type) {
	case nil, bool, string, float64, []any, map[string]any:
		return value, nil
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// ValidateJSON parses raw JSON and validates it against the named schema.
func (v *Validator) ValidateJSON(name string, raw []byte) error {
	var value any
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&value); err != nil {
		return fmt.Errorf("%s: invalid JSON: %w", name, err)
	}
	if dec.More() {
		return fmt.Errorf("%s: trailing JSON data", name)
	}
	return v.Validate(name, value)
}

// DecodeJSON strictly decodes raw JSON into dst after schema validation.
// jsonschema-go validates generic JSON values, not Go structs, so we validate
// the decoded value before decoding into the typed destination.
func (v *Validator) DecodeJSON(name string, raw []byte, dst any) error {
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return fmt.Errorf("%s: invalid JSON: %w", name, err)
	}
	if err := v.Validate(name, value); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("%s: decode: %w", name, err)
	}
	return nil
}

func marshalCanonical(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}
