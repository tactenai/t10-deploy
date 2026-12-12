package catalog

import (
	"strings"
	"testing"
	"testing/fstest"
)

func TestParseRejects(t *testing.T) {
	cases := []struct{ name, file, yaml, want string }{
		{"unknown key", "a.yaml", "id: a\nbogus: 1\n", "bogus"},
		{"bad id", "A.yaml", "id: A\n", "lower case"},
		{"id differs from file name", "b.yaml", "id: a\n", `want "b"`},
		{"settings not a map", "a.yaml", "id: a\nsettings: [x]\n", "settings: want a map"},
		{"unknown setting type", "a.yaml", "id: a\nsettings:\n  x: {type: float}\n", `type "float"`},
		{"enum without values", "a.yaml", "id: a\nsettings:\n  x: {type: enum}\n", "needs values"},
		{"services not a map", "a.yaml", "id: a\nservices: [x]\n", "services: want a map"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Parse([]byte(c.yaml), c.file)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %v, want one containing %q", err, c.want)
			}
		})
	}
}

func TestParseSettingTypeDefaults(t *testing.T) {
	m, err := Parse([]byte("id: a\nsettings:\n  plain: {}\n  pick: {values: [x, y]}\n"), "a.yaml")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, s := range m.settings {
		got[s.Name] = s.Type
	}
	if got["plain"] != "string" || got["pick"] != "enum" {
		t.Fatalf("types %v, want plain=string pick=enum", got)
	}
}

func TestLoadNeedsCoreAndRefusesDuplicates(t *testing.T) {
	none := fstest.MapFS{"a.yaml": {Data: []byte("id: a\n")}}
	if _, err := Load(none); err == nil || !strings.Contains(err.Error(), "no core module") {
		t.Fatalf("catalog without core: %v", err)
	}
	one := fstest.MapFS{"core.yaml": {Data: []byte("id: core\n")}}
	two := fstest.MapFS{"core.yaml": {Data: []byte("id: core\n")}}
	if _, err := Load(one, two); err == nil {
		t.Fatal("two files with the same module id loaded")
	}
}

func TestServiceOwner(t *testing.T) {
	fsys := fstest.MapFS{
		"core.yaml": {Data: []byte("id: core\nservices:\n  auth-server: {port: 8081}\n")},
		"ti.yaml":   {Data: []byte("id: ti\nservices:\n  agent-ti: {port: 18120}\n")},
	}
	c, err := Load(fsys)
	if err != nil {
		t.Fatal(err)
	}
	if o := c.ServiceOwner("agent-ti"); o == nil || o.ID != "ti" {
		t.Fatalf("owner of agent-ti: %v", o)
	}
	if o := c.ServiceOwner("nope"); o != nil {
		t.Fatalf("owner of an unknown service: %v", o.ID)
	}
}
