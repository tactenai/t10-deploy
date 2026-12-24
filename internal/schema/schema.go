// Package schema makes the JSON Schema for t10.yaml and for module files, from
// the tables the parsers use, so an editor can complete and check them and the
// two can't drift: a test fails when the schema and the tool disagree.
package schema

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"

	"t10-deploy/internal/catalog"
	"t10-deploy/internal/config"
)

type obj = map[string]any

// A value may be a reference, ${NAME}, in place of its type.
var ref = obj{"type": "string", "pattern": `\$\{`}

func orRef(schema obj) obj { return obj{"anyOf": []any{schema, ref}} }

func keys(names []string, props obj) obj {
	if props == nil {
		props = obj{}
	}
	for _, n := range names {
		if _, ok := props[n]; !ok {
			props[n] = obj{}
		}
	}
	return obj{"type": "object", "properties": props, "additionalProperties": false}
}

func enumOf(vals []string) obj {
	a := make([]any, len(vals))
	for i, v := range vals {
		a[i] = v
	}
	return obj{"enum": a}
}

func endpoint() obj {
	return obj{"oneOf": []any{
		obj{"const": "internal"},
		obj{"type": "object", "properties": obj{"url": obj{"type": "string"}, "secret": obj{"type": "string"}},
			"additionalProperties": false, "oneOf": []any{obj{"required": []string{"url"}}, obj{"required": []string{"secret"}}}},
	}}
}

// Config is the schema of t10.yaml, with each module of the catalog and its settings.
func Config(cat *catalog.Catalog) obj {
	modules := obj{}
	for _, id := range cat.IDs() {
		m := cat.Modules[id]
		settings := obj{}
		for _, s := range m.SettingList() {
			settings[s.Name] = settingSchema(s)
		}
		onOff := []any{obj{"enum": []string{"on", "off", "true", "false", "yes", "no"}}, obj{"type": "boolean"}}
		if id != catalog.Core {
			onOff = append(onOff, obj{"type": "object", "properties": settings, "additionalProperties": false})
		} else {
			onOff = []any{obj{"enum": []string{"on", "true", "yes"}}, obj{"type": "boolean", "const": true}, obj{"type": "object", "properties": settings, "additionalProperties": false}}
		}
		modules[id] = obj{"description": m.Title + ". " + m.Summary, "oneOf": onOff}
	}
	props := obj{
		"name":           obj{"type": "string", "pattern": "^[a-z0-9][a-z0-9-]*$"},
		"target":         enumOf(config.Targets),
		"mode":           enumOf(config.Modes),
		"release":        obj{"type": "string", "description": "A pin set: embedded in the tool, cached, or fetched."},
		"release_digest": obj{"type": "string", "pattern": "^[0-9a-fA-F]{64}$"},
		"namespace":      obj{"type": "string"},
		"infra": keys(config.InfraKeys, obj{
			"postgres": endpoint(), "livekit": endpoint(), "secrets": enumOf(config.InfraSecrets)}),
		"expose": keys(config.ExposeKeys, obj{
			"domain": obj{"type": "string"},
			"public": obj{"type": "object", "additionalProperties": obj{"type": "string"}},
			"compose": keys(config.ExposeCompose, obj{
				"bind": obj{"type": "string"}, "port_offset": obj{"type": "integer"}}),
			"kubernetes": obj{"oneOf": []any{
				enumOf(config.ExposeKubeMode),
				keys(config.ExposeKubeKeys, obj{
					"domain": obj{"type": "string"}, "tls": enumOf(config.ExposeTLS),
					"components": obj{"type": "string"}, "ingress": obj{"type": "boolean"}}),
			}},
		}),
		"images":       obj{"type": "object", "additionalProperties": obj{"type": "string"}},
		"local_builds": obj{"type": "boolean"},
		"modules": obj{"type": "object", "properties": modules,
			"additionalProperties": obj{"description": "A module from module_paths."}},
		"module_paths": obj{"type": "array", "items": obj{"oneOf": []any{
			obj{"type": "string"},
			obj{"type": "object", "properties": obj{
				"url": obj{"type": "string", "pattern": `^https://.*\.yaml$`}, "sha256": obj{"type": "string", "pattern": "^[0-9a-fA-F]{64}$"}},
				"required": config.ModuleURLKeys, "additionalProperties": false},
		}}},
	}
	return obj{
		"$schema":              "https://json-schema.org/draft/2020-12/schema",
		"$id":                  "https://github.com/tactenai/t10-deploy/schema/t10.schema.json",
		"title":                "t10.yaml",
		"description":          "What a t10 deployment runs. Checked by t10-deploy; this schema is for editors.",
		"type":                 "object",
		"properties":           keys(config.TopKeys, props)["properties"],
		"required":             []string{"target", "release"},
		"additionalProperties": false,
	}
}

func settingSchema(s catalog.Setting) obj {
	var t obj
	switch s.Type {
	case "boolean":
		t = orRef(obj{"type": "boolean"})
	case "number":
		t = orRef(obj{"type": "number"})
	case "enum":
		vals := make([]string, len(s.Values))
		copy(vals, s.Values)
		t = orRef(enumOf(vals))
	case "list":
		t = obj{"type": "array"}
	case "json":
		t = obj{"type": []string{"array", "object", "string"}}
	default:
		t = obj{}
	}
	if s.Doc != "" {
		t["description"] = s.Doc
	}
	return t
}

// Module is the schema of a module file, from the Module struct's yaml tags.
func Module() obj {
	props := obj{}
	typ := reflect.TypeOf(catalog.Module{})
	for i := 0; i < typ.NumField(); i++ {
		tag := strings.Split(typ.Field(i).Tag.Get("yaml"), ",")[0]
		if tag == "" || tag == "-" {
			continue
		}
		props[tag] = fieldSchema(typ.Field(i).Type)
	}
	return obj{
		"$schema":              "https://json-schema.org/draft/2020-12/schema",
		"$id":                  "https://github.com/tactenai/t10-deploy/schema/module.schema.json",
		"title":                "A t10 module file",
		"type":                 "object",
		"properties":           props,
		"required":             []string{"id", "title"},
		"additionalProperties": false,
	}
}

func fieldSchema(t reflect.Type) obj {
	switch t.Kind() {
	case reflect.String:
		return obj{"type": "string"}
	case reflect.Int:
		return obj{"type": "integer"}
	case reflect.Slice:
		return obj{"type": "array"}
	case reflect.Map, reflect.Struct:
		return obj{"type": "object"}
	}
	return obj{} // yaml.Node: any
}

// JSON is a schema as the indented, key-sorted text committed to schema/.
func JSON(v obj) ([]byte, error) {
	b, err := json.MarshalIndent(v, "", "  ") // map keys are sorted by encoding/json
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// Names lists the files the command writes.
func Names() []string {
	n := []string{"module.schema.json", "t10.schema.json"}
	sort.Strings(n)
	return n
}
