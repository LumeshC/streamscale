package intelligence

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
)

// User JSON Schema limits for the structured feature (spec §3). The worker re-checks them.
const (
	MaxSchemaBytes      = 16 << 10
	MaxSchemaDepth      = 5
	MaxSchemaProperties = 50
	MaxEnumValues       = 50
)

var (
	propertyName  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
	schemaTypes   = []string{"object", "array", "string", "number", "integer", "boolean"}
	allowedKeys   = []string{"type", "properties", "required", "items", "enum", "description", "title", "format", "minItems", "maxItems", "additionalProperties"}
	annotationKey = map[string]bool{"description": true, "title": true, "format": true}
)

type schemaChecker struct {
	props    int
	problems []string
}

func (c *schemaChecker) fail(path, msg string) {
	if len(c.problems) < 5 {
		c.problems = append(c.problems, path+": "+msg)
	}
}

// ValidateUserSchema checks a schema against the supported subset and returns its
// canonical form (compact, sorted keys) or the problems found.
func ValidateUserSchema(raw json.RawMessage) (json.RawMessage, []string) {
	if len(raw) > MaxSchemaBytes {
		return nil, []string{fmt.Sprintf("is larger than %d bytes", MaxSchemaBytes)}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return nil, []string{"is not valid JSON"}
	}
	root, ok := doc.(map[string]any)
	if !ok || root["type"] != "object" {
		return nil, []string{"the root must be an object schema ({\"type\": \"object\", \"properties\": {...}})"}
	}
	c := &schemaChecker{}
	c.node(root, "schema", 1)
	if c.props > MaxSchemaProperties {
		c.fail("schema", fmt.Sprintf("has %d properties; at most %d are allowed", c.props, MaxSchemaProperties))
	}
	if len(c.problems) > 0 {
		return nil, c.problems
	}
	canon, _ := json.Marshal(doc)
	return canon, nil
}

func (c *schemaChecker) node(n map[string]any, path string, depth int) {
	if depth > MaxSchemaDepth {
		c.fail(path, fmt.Sprintf("nesting deeper than %d levels is not supported", MaxSchemaDepth))
		return
	}
	keys := make([]string, 0, len(n))
	for k := range n {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !slices.Contains(allowedKeys, k) {
			c.fail(path, fmt.Sprintf("keyword %q is not supported (allowed: type, properties, required, items, enum, description, title, format, minItems, maxItems, additionalProperties)", k))
		}
		if annotationKey[k] {
			if _, ok := n[k].(string); !ok {
				c.fail(path+"."+k, "must be a string")
			}
		}
	}
	if enum, ok := n["enum"]; ok {
		vals, ok := enum.([]any)
		if !ok || len(vals) == 0 || len(vals) > MaxEnumValues {
			c.fail(path+".enum", fmt.Sprintf("must be a list of 1-%d values", MaxEnumValues))
			return
		}
		for _, v := range vals {
			switch v.(type) {
			case string, json.Number, bool:
			default:
				c.fail(path+".enum", "values must be strings, numbers or booleans")
				return
			}
		}
	}
	t, hasType := n["type"].(string)
	if !hasType {
		if _, ok := n["enum"]; !ok {
			c.fail(path, "needs a \"type\" (one of object, array, string, number, integer, boolean)")
		}
		return
	}
	if !slices.Contains(schemaTypes, t) {
		c.fail(path+".type", "must be one of object, array, string, number, integer, boolean")
		return
	}
	if ap, ok := n["additionalProperties"]; ok && ap != false {
		c.fail(path+".additionalProperties", "only false is supported")
	}
	switch t {
	case "object":
		props, ok := n["properties"].(map[string]any)
		if !ok || len(props) == 0 {
			c.fail(path, "an object needs at least one entry in \"properties\"")
			return
		}
		names := make([]string, 0, len(props))
		for name := range props {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			c.props++
			if !propertyName.MatchString(name) {
				c.fail(path+".properties", fmt.Sprintf("property name %q must match [A-Za-z_][A-Za-z0-9_]* (at most 64 characters)", name))
				continue
			}
			sub, ok := props[name].(map[string]any)
			if !ok {
				c.fail(path+".properties."+name, "must be a schema object")
				continue
			}
			c.node(sub, path+".properties."+name, depth+1)
		}
		if req, ok := n["required"]; ok {
			list, ok := req.([]any)
			if !ok {
				c.fail(path+".required", "must be a list of property names")
				return
			}
			for _, r := range list {
				s, ok := r.(string)
				if !ok || props[s] == nil {
					c.fail(path+".required", fmt.Sprintf("%v is not a property of this object", r))
				}
			}
		}
	case "array":
		items, ok := n["items"].(map[string]any)
		if !ok {
			c.fail(path, "an array needs an \"items\" schema")
			return
		}
		for _, k := range []string{"minItems", "maxItems"} {
			if v, ok := n[k]; ok {
				num, ok := v.(json.Number)
				if i, err := num.Int64(); !ok || err != nil || i < 0 || i > 1000 {
					c.fail(path+"."+k, "must be an integer from 0 to 1000")
				}
			}
		}
		c.node(items, path+".items", depth+1)
	default:
		for _, k := range []string{"properties", "items", "required"} {
			if _, ok := n[k]; ok {
				c.fail(path+"."+k, fmt.Sprintf("is only valid for %s schemas", map[string]string{"properties": "object", "required": "object", "items": "array"}[k]))
			}
		}
	}
}
