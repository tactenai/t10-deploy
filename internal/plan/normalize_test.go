package plan

import (
	"testing"

	"t10-deploy/internal/catalog"
)

// YAML reads a bare on and off as booleans, and a quoted one as a string; an
// enum of on/off and a boolean setting must each take both spellings.
func TestNormalize(t *testing.T) {
	boolean := catalog.Setting{Type: "boolean"}
	enum := catalog.Setting{Type: "enum", Values: []string{"on", "off", "x"}}
	str := catalog.Setting{Type: "string"}
	cases := []struct {
		s    catalog.Setting
		in   any
		want any
	}{
		{boolean, "on", true},
		{boolean, "off", false},
		{boolean, true, true},
		{boolean, "maybe", "maybe"},
		{enum, true, "on"},
		{enum, false, "off"},
		{enum, "x", "x"},
		{str, true, true}, // other types are left as written
		{str, "on", "on"},
	}
	for _, c := range cases {
		if got := normalize(c.s, c.in); got != c.want {
			t.Errorf("normalize(%s, %#v) = %#v, want %#v", c.s.Type, c.in, got, c.want)
		}
	}
}
