package flowhost

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"

	"github.com/google/jsonschema-go/jsonschema"
)

const MaxOutputSchemaBytes = 64 << 10
const MaxOutputSchemaNodes = 256

var allowedSchemaKeywords = map[string]bool{
	"type": true, "properties": true, "required": true,
	"additionalProperties": true, "items": true, "enum": true, "const": true,
	"minLength": true, "maxLength": true, "minItems": true, "maxItems": true,
	"minProperties": true, "maxProperties": true,
	"minimum": true, "maximum": true, "exclusiveMinimum": true,
	"exclusiveMaximum": true, "multipleOf": true,
}

var allowedSchemaTypes = map[string]bool{
	"null": true, "boolean": true, "object": true, "array": true,
	"number": true, "integer": true, "string": true,
}

// CompileFlowOutputSchema freezes and compiles the deliberately bounded schema
// subset from doc/92. It has no remote Loader: references and unknown keywords
// are rejected before the compiler can resolve anything.
func CompileFlowOutputSchema(data []byte) (*jsonschema.Resolved, error) {
	if len(data) > MaxOutputSchemaBytes {
		return nil, fmt.Errorf("output schema exceeds %d bytes", MaxOutputSchemaBytes)
	}
	if err := ValidateStrictJSON(data, MaxJSONDepth); err != nil {
		return nil, fmt.Errorf("output schema JSON: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var root any
	if err := dec.Decode(&root); err != nil {
		return nil, err
	}
	object, ok := root.(map[string]any)
	if !ok {
		return nil, errors.New("output schema must be an object")
	}
	nodes := 0
	if err := checkSchemaNode(object, 0, &nodes); err != nil {
		return nil, err
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(data, &schema); err != nil {
		return nil, fmt.Errorf("compile output schema: %w", err)
	}
	resolved, err := schema.Resolve(&jsonschema.ResolveOptions{Loader: nil})
	if err != nil {
		return nil, fmt.Errorf("compile output schema: %w", err)
	}
	return resolved, nil
}

// ValidateFlowOutputSchema is the Driver-side admission check. A non-nil error
// must become failed/output_schema_invalid before a child process starts.
func ValidateFlowOutputSchema(data []byte) error {
	_, err := CompileFlowOutputSchema(data)
	return err
}

func checkSchemaNode(node map[string]any, depth int, count *int) error {
	*count++
	if *count > MaxOutputSchemaNodes {
		return errors.New("output schema exceeds 256 nodes")
	}
	if depth > MaxJSONDepth {
		return errors.New("output schema nesting exceeds 32 levels")
	}
	for key, value := range node {
		if !allowedSchemaKeywords[key] {
			return fmt.Errorf("output schema keyword %q is not allowed", key)
		}
		switch key {
		case "type":
			name, ok := value.(string)
			if !ok || !allowedSchemaTypes[name] {
				return errors.New("output schema type must be one allowed type string")
			}
		case "properties":
			properties, ok := value.(map[string]any)
			if !ok {
				return errors.New("properties must be an object")
			}
			for _, child := range properties {
				childObject, ok := child.(map[string]any)
				if !ok {
					return errors.New("property schema must be an object")
				}
				if err := checkSchemaNode(childObject, depth+1, count); err != nil {
					return err
				}
			}
		case "required":
			if err := checkStringArray(value, "required"); err != nil {
				return err
			}
		case "additionalProperties":
			if _, ok := value.(bool); !ok {
				return errors.New("additionalProperties accepts only a boolean")
			}
		case "items":
			child, ok := value.(map[string]any)
			if !ok {
				return errors.New("items must be one schema object")
			}
			if err := checkSchemaNode(child, depth+1, count); err != nil {
				return err
			}
		case "enum":
			values, ok := value.([]any)
			if !ok || len(values) == 0 {
				return errors.New("enum must be a non-empty array")
			}
		case "const":
			// Any already depth-checked JSON value is a valid constant.
		case "minLength", "maxLength", "minItems", "maxItems", "minProperties", "maxProperties":
			if err := checkNonNegativeInteger(value, key); err != nil {
				return err
			}
		case "minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum":
			if _, ok := value.(json.Number); !ok {
				return fmt.Errorf("%s must be a number", key)
			}
		case "multipleOf":
			number, ok := value.(json.Number)
			if !ok {
				return errors.New("multipleOf must be a number")
			}
			v, err := strconv.ParseFloat(number.String(), 64)
			if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
				return errors.New("multipleOf must be a positive finite number")
			}
		}
	}
	return nil
}

func checkStringArray(value any, keyword string) error {
	items, ok := value.([]any)
	if !ok {
		return fmt.Errorf("%s must be an array of strings", keyword)
	}
	seen := map[string]bool{}
	for _, item := range items {
		name, ok := item.(string)
		if !ok || seen[name] {
			return fmt.Errorf("%s must contain unique strings", keyword)
		}
		seen[name] = true
	}
	return nil
}

func checkNonNegativeInteger(value any, keyword string) error {
	number, ok := value.(json.Number)
	if !ok {
		return fmt.Errorf("%s must be a non-negative integer", keyword)
	}
	v, err := strconv.ParseInt(number.String(), 10, 64)
	if err != nil || v < 0 {
		return fmt.Errorf("%s must be a non-negative integer", keyword)
	}
	return nil
}
