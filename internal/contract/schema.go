package contract

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"math"
	"math/big"
	"reflect"
	"sort"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/hamzahraihan/antakarsa/schemas"
)

// supportedSchemaKeywords is the closed set of JSON Schema keywords this
// validator implements. A keyword outside this set is rejected when the schema
// is loaded, so a newly added constraint can never be silently ignored.
var supportedSchemaKeywords = map[string]bool{
	"$schema":              true,
	"$id":                  true,
	"title":                true,
	"description":          true,
	"type":                 true,
	"enum":                 true,
	"const":                true,
	"required":             true,
	"properties":           true,
	"additionalProperties": true,
	"items":                true,
	"minItems":             true,
	"minLength":            true,
	"exclusiveMinimum":     true,
	"maximum":              true,
	"format":               true,
	"default":              true,
	"$defs":                true,
}

// schemaCache holds one cached load per schema name. The embedded FS is
// immutable for the life of the process, so a schema decoded once never
// changes and can be reused by every later caller instead of being read,
// decoded and keyword-walked on each request.
var schemaCache sync.Map // map[string]func() (map[string]any, error)

// LoadSchema reads <name>.json from the embedded schemas.FS and checks that
// every keyword in the document is implemented. Extra files in the embedded
// set are harmless: only the requested name is read. Each named schema is
// loaded once per process and the same result (including any error) is
// served from the cache thereafter; the returned map is therefore shared
// and callers must not mutate it. loadSchema stays uncached so tests can
// inject a different document under the same name.
func LoadSchema(name string) (map[string]any, error) {
	load := func() (map[string]any, error) {
		return loadSchema(schemas.FS, name)
	}
	cached, _ := schemaCache.LoadOrStore(name, sync.OnceValues(load))
	return cached.(func() (map[string]any, error))()
}

// loadSchema is the filesystem-independent implementation used by LoadSchema
// and by tests that inject a schema document.
func loadSchema(fsys fs.FS, name string) (map[string]any, error) {
	path := name + ".json"
	data, err := fs.ReadFile(fsys, path)
	if err != nil {
		return nil, fmt.Errorf("read schema %q: %w", path, err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var schema map[string]any
	if err := dec.Decode(&schema); err != nil {
		return nil, fmt.Errorf("decode schema %q: %w", path, err)
	}
	if err := checkSchemaKeywords(schema, path); err != nil {
		return nil, fmt.Errorf("load schema %q: %w", path, err)
	}
	return schema, nil
}

// ValidateArgs decodes raw as JSON with json.Number preservation, rejects any
// trailing token, and validates the result against the tool's top-level
// schema. Numeric values must be JSON numbers; integer types additionally
// require an integral value.
func ValidateArgs(tool string, raw []byte) error {
	schema, err := LoadSchema(tool)
	if err != nil {
		return fmt.Errorf("validate args for %q: %w", tool, err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return fmt.Errorf("validate args for %q: decode JSON: %w: %w", tool, err, ErrInvalidInput)
	}
	var trailing any
	switch err := dec.Decode(&trailing); err {
	case io.EOF:
		// Exactly one JSON document, as required.
	case nil:
		return fmt.Errorf("validate args for %q: trailing JSON token: %w", tool, ErrInvalidInput)
	default:
		return fmt.Errorf("validate args for %q: decode trailing JSON: %w: %w", tool, err, ErrInvalidInput)
	}
	if err := validateValue(schema, value, "$"); err != nil {
		return fmt.Errorf("validate args for %q: %w", tool, err)
	}
	return nil
}

// ValidateResult validates value against the tool's $defs.result schema. The
// value is normalised through JSON with UseNumber first, so callers may pass a
// struct, a map containing float64, or already-decoded json.Number values.
func ValidateResult(tool string, value any) error {
	schema, err := LoadSchema(tool)
	if err != nil {
		return fmt.Errorf("validate result for %q: %w", tool, err)
	}
	defs, ok := schema["$defs"].(map[string]any)
	if !ok {
		return fmt.Errorf("validate result for %q: schema has no $defs: %w", tool, ErrInvalidInput)
	}
	resultSchema, ok := defs["result"].(map[string]any)
	if !ok {
		return fmt.Errorf("validate result for %q: schema has no $defs.result: %w", tool, ErrInvalidInput)
	}
	normalised, err := normalise(value)
	if err != nil {
		return fmt.Errorf("validate result for %q: %w", tool, err)
	}
	if err := validateValue(resultSchema, normalised, "$.result"); err != nil {
		return fmt.Errorf("validate result for %q: %w", tool, err)
	}
	return nil
}

// normalise round-trips a Go value through JSON so that every number becomes
// a json.Number, matching the representation used by ValidateArgs.
func normalise(value any) (any, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("marshal result: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var out any
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("decode result: %w", err)
	}
	return out, nil
}

// checkSchemaKeywords walks every schema object in a document and rejects any
// keyword the validator does not implement. Keys are visited in sorted order
// so error messages are deterministic.
func checkSchemaKeywords(node any, path string) error {
	obj, ok := node.(map[string]any)
	if !ok {
		return nil
	}
	keys := make([]string, 0, len(obj))
	for key := range obj {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if !supportedSchemaKeywords[key] {
			return fmt.Errorf("unsupported keyword %q in schema %s: %w", key, path, ErrInvalidInput)
		}
		val := obj[key]
		switch key {
		case "$defs", "properties":
			children, ok := val.(map[string]any)
			if !ok {
				return fmt.Errorf("schema %s.%s must be an object: %w", path, key, ErrInvalidInput)
			}
			childKeys := make([]string, 0, len(children))
			for name := range children {
				childKeys = append(childKeys, name)
			}
			sort.Strings(childKeys)
			for _, name := range childKeys {
				if err := checkSchemaKeywords(children[name], path+"."+key+"."+name); err != nil {
					return err
				}
			}
		case "items":
			if _, ok := val.(map[string]any); !ok {
				return fmt.Errorf("schema %s.items must be an object: %w", path, ErrInvalidInput)
			}
			if err := checkSchemaKeywords(val, path+".items"); err != nil {
				return err
			}
		case "additionalProperties":
			if allowed, ok := val.(bool); !ok || allowed {
				return fmt.Errorf("schema %s.additionalProperties: only false is supported: %w", path, ErrInvalidInput)
			}
		case "format":
			if format, ok := val.(string); !ok || format != "date-time" {
				return fmt.Errorf("schema %s.format: only %q is supported: %w", path, "date-time", ErrInvalidInput)
			}
		case "type":
			if err := checkTypeValues(val, path); err != nil {
				return err
			}
		case "required", "enum":
			if _, ok := val.([]any); !ok {
				return fmt.Errorf("schema %s.%s must be an array: %w", path, key, ErrInvalidInput)
			}
		case "minItems", "minLength", "exclusiveMinimum", "maximum":
			if _, ok := asRat(val); !ok {
				return fmt.Errorf("schema %s.%s must be a number: %w", path, key, ErrInvalidInput)
			}
		}
	}
	return nil
}

// checkTypeValues rejects type names the validator does not implement.
func checkTypeValues(value any, path string) error {
	check := func(name string) error {
		switch name {
		case "object", "array", "string", "number", "integer", "boolean", "null":
			return nil
		default:
			return fmt.Errorf("unsupported type %q in schema %s.type: %w", name, path, ErrInvalidInput)
		}
	}
	switch t := value.(type) {
	case string:
		return check(t)
	case []any:
		for _, entry := range t {
			name, ok := entry.(string)
			if !ok {
				return fmt.Errorf("schema %s.type has a non-string entry: %w", path, ErrInvalidInput)
			}
			if err := check(name); err != nil {
				return err
			}
		}
		return nil
	default:
		return fmt.Errorf("schema %s.type must be a string or array: %w", path, ErrInvalidInput)
	}
}

// validateValue applies every implemented keyword of schema to value.
func validateValue(schema map[string]any, value any, path string) error {
	if err := validateType(schema, value, path); err != nil {
		return err
	}
	if err := validateEnumConst(schema, value, path); err != nil {
		return err
	}
	if err := validateNumber(schema, value, path); err != nil {
		return err
	}
	switch v := value.(type) {
	case map[string]any:
		return validateObject(schema, v, path)
	case []any:
		return validateArray(schema, v, path)
	case string:
		return validateString(schema, v, path)
	default:
		return nil
	}
}

// validateType checks the type keyword, including union types.
func validateType(schema map[string]any, value any, path string) error {
	raw, present := schema["type"]
	if !present {
		return nil
	}
	var types []string
	switch t := raw.(type) {
	case string:
		types = []string{t}
	case []any:
		for _, entry := range t {
			name, ok := entry.(string)
			if !ok {
				return schemaError(path, "type has a non-string entry")
			}
			types = append(types, name)
		}
	default:
		return schemaError(path, "type must be a string or array")
	}
	for _, name := range types {
		if matchesType(name, value) {
			return nil
		}
	}
	return schemaError(path, "expected type %v, got %T", types, value)
}

// matchesType reports whether value satisfies one JSON Schema type name.
func matchesType(name string, value any) bool {
	switch name {
	case "object":
		_, ok := value.(map[string]any)
		return ok
	case "array":
		_, ok := value.([]any)
		return ok
	case "string":
		_, ok := value.(string)
		return ok
	case "boolean":
		_, ok := value.(bool)
		return ok
	case "null":
		return value == nil
	case "number":
		_, ok := value.(json.Number)
		return ok
	case "integer":
		n, ok := value.(json.Number)
		if !ok {
			return false
		}
		r, ok := new(big.Rat).SetString(string(n))
		return ok && r.IsInt()
	default:
		return false
	}
}

// validateEnumConst checks the enum and const keywords.
func validateEnumConst(schema map[string]any, value any, path string) error {
	if raw, present := schema["enum"]; present {
		choices, ok := raw.([]any)
		if !ok {
			return schemaError(path, "enum must be an array")
		}
		found := false
		for _, choice := range choices {
			if jsonEqual(value, choice) {
				found = true
				break
			}
		}
		if !found {
			return schemaError(path, "value %v is not in enum %v", value, choices)
		}
	}
	if raw, present := schema["const"]; present {
		if !jsonEqual(value, raw) {
			return schemaError(path, "value %v does not equal const %v", value, raw)
		}
	}
	return nil
}

// validateNumber checks the exclusiveMinimum and maximum keywords.
func validateNumber(schema map[string]any, value any, path string) error {
	if raw, present := schema["exclusiveMinimum"]; present {
		bound, ok := asRat(raw)
		if !ok {
			return schemaError(path, "exclusiveMinimum must be a number")
		}
		n, ok := asRat(value)
		if !ok {
			return schemaError(path, "exclusiveMinimum applies to numbers, got %T", value)
		}
		if n.Cmp(bound) <= 0 {
			return schemaError(path, "value %v must be greater than exclusiveMinimum %v", value, raw)
		}
	}
	if raw, present := schema["maximum"]; present {
		bound, ok := asRat(raw)
		if !ok {
			return schemaError(path, "maximum must be a number")
		}
		n, ok := asRat(value)
		if !ok {
			return schemaError(path, "maximum applies to numbers, got %T", value)
		}
		if n.Cmp(bound) > 0 {
			return schemaError(path, "value %v must be at most maximum %v", value, raw)
		}
	}
	return nil
}

// validateObject checks required, properties and additionalProperties.
func validateObject(schema map[string]any, obj map[string]any, path string) error {
	props, _ := schema["properties"].(map[string]any)
	if raw, present := schema["required"]; present {
		required, ok := raw.([]any)
		if !ok {
			return schemaError(path, "required must be an array")
		}
		for _, entry := range required {
			name, ok := entry.(string)
			if !ok {
				return schemaError(path, "required has a non-string entry")
			}
			if _, present := obj[name]; !present {
				return schemaError(path, "missing required property %q", name)
			}
		}
	}
	keys := make([]string, 0, len(obj))
	for name := range obj {
		keys = append(keys, name)
	}
	sort.Strings(keys)
	for _, name := range keys {
		sub, known := props[name]
		if !known {
			if raw, present := schema["additionalProperties"]; present {
				if allowed, ok := raw.(bool); ok && !allowed {
					return schemaError(path, "additional property %q is not allowed", name)
				}
			}
			continue
		}
		subSchema, ok := sub.(map[string]any)
		if !ok {
			return schemaError(path, "property %q has a non-object schema", name)
		}
		if err := validateValue(subSchema, obj[name], path+"."+name); err != nil {
			return err
		}
	}
	return nil
}

// validateArray checks minItems and items.
func validateArray(schema map[string]any, arr []any, path string) error {
	if raw, present := schema["minItems"]; present {
		min, ok := nonNegativeInt(raw)
		if !ok {
			return schemaError(path, "minItems must be a non-negative integer")
		}
		if len(arr) < min {
			return schemaError(path, "array has %d items, minItems is %d", len(arr), min)
		}
	}
	if raw, present := schema["items"]; present {
		sub, ok := raw.(map[string]any)
		if !ok {
			return schemaError(path, "items must be an object schema")
		}
		for i, item := range arr {
			if err := validateValue(sub, item, fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	}
	return nil
}

// validateString checks minLength and format.
func validateString(schema map[string]any, s string, path string) error {
	if raw, present := schema["minLength"]; present {
		min, ok := nonNegativeInt(raw)
		if !ok {
			return schemaError(path, "minLength must be a non-negative integer")
		}
		if utf8.RuneCountInString(s) < min {
			return schemaError(path, "string is shorter than minLength %d", min)
		}
	}
	if raw, present := schema["format"]; present {
		format, ok := raw.(string)
		if !ok {
			return schemaError(path, "format must be a string")
		}
		if format != "date-time" {
			return schemaError(path, "unsupported format %q", format)
		}
		if _, err := time.Parse(time.RFC3339Nano, s); err != nil {
			return schemaError(path, "string %q is not a valid date-time: %v", s, err)
		}
	}
	return nil
}

// schemaError builds a validation error that keeps ErrInvalidInput reachable.
func schemaError(path, format string, args ...any) error {
	return fmt.Errorf("%s: %s: %w", path, fmt.Sprintf(format, args...), ErrInvalidInput)
}

// asRat converts a JSON number (or a Go float64 from a hand-built schema) to
// an exact rational. Non-finite floats are rejected rather than panicking.
func asRat(value any) (*big.Rat, bool) {
	switch n := value.(type) {
	case json.Number:
		return new(big.Rat).SetString(string(n))
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) {
			return nil, false
		}
		return new(big.Rat).SetFloat64(n), true
	default:
		return nil, false
	}
}

// nonNegativeInt converts a JSON number to a non-negative int.
func nonNegativeInt(value any) (int, bool) {
	r, ok := asRat(value)
	if !ok || !r.IsInt() || r.Sign() < 0 {
		return 0, false
	}
	n := r.Num().Int64()
	if n > int64(math.MaxInt) {
		return 0, false
	}
	return int(n), true
}

// jsonEqual compares two decoded JSON values, treating numerically equal
// numbers as equal regardless of their textual representation.
func jsonEqual(a, b any) bool {
	if ar, ok := asRat(a); ok {
		br, ok := asRat(b)
		return ok && ar.Cmp(br) == 0
	}
	return reflect.DeepEqual(a, b)
}
