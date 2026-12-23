package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func parse(t *testing.T, y string) (*Config, error) {
	t.Helper()
	return Parse([]byte(y), "/x/t10.yaml", map[string]string{"SET": "v"})
}

func TestMisspelledKeySuggests(t *testing.T) {
	_, err := parse(t, "target: compose\nrelease: r\nmodlues: {}\n")
	var e *Error
	if !errors.As(err, &e) || e.Path != "modlues" || !strings.Contains(e.Msg, "did you mean modules") {
		t.Fatalf("got %v", err)
	}
}

func TestUnknownTarget(t *testing.T) {
	_, err := parse(t, "target: swarm\nrelease: r\n")
	if err == nil || !strings.Contains(err.Error(), "compose, kubernetes") {
		t.Fatalf("got %v", err)
	}
}

func TestModuleChoices(t *testing.T) {
	c, err := parse(t, "target: compose\nrelease: r\nmodules:\n  voice: {stt: openai, tts: openai}\n  ti: on\n  knowledge: off\n")
	if err != nil {
		t.Fatal(err)
	}
	v, _ := c.Choice("voice")
	if !v.On || v.Settings["stt"] != "openai" {
		t.Fatalf("voice: %+v", v)
	}
	if k, _ := c.Choice("knowledge"); k.On {
		t.Fatal("knowledge should be off")
	}
	if _, err := parse(t, "target: compose\nrelease: r\nmodules:\n  ti: maybe\n"); err == nil {
		t.Fatal("want an error for maybe")
	}
}

func TestDefaultsAndName(t *testing.T) {
	c, err := Parse([]byte("target: compose\nrelease: r\n"), "/x/t10.light.yaml", nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.Name != "t10-light" || c.Mode != "local" || c.Expose.PortOffset != 20000 || c.Expose.Bind != "127.0.0.1" {
		t.Fatalf("%+v", c)
	}
	if _, err := parse(t, "name: Bad_Name\ntarget: compose\nrelease: r\n"); err == nil {
		t.Fatal("want an error for the name")
	}
}

func TestRefs(t *testing.T) {
	refs := Refs("${A:-${B:-x}} and ${C:?set C} ${D}")
	var names []string
	for _, r := range refs {
		names = append(names, r.Name)
	}
	if strings.Join(names, ",") != "A,B,C,D" {
		t.Fatalf("names %v", names)
	}
	if !refs[0].HasDef || !refs[1].HasDef || refs[2].Required != "set C" || refs[3].HasDef {
		t.Fatalf("%+v", refs)
	}
	if !IsRef("${A:-${B:-x}}") || IsRef("x${A}") || IsRef("$${A}") {
		t.Fatal("IsRef")
	}
}

func TestExpand(t *testing.T) {
	c := &Config{Env: map[string]string{"B": "bee"}}
	out, missing := c.Expand("${A:-${B:-x}}/${C}/$${D}")
	if out != "bee//${D}" || len(missing) != 1 || missing[0] != "C" {
		t.Fatalf("%q %v", out, missing)
	}
}

func TestInfraAndExpose(t *testing.T) {
	c, err := parse(t, `target: kubernetes
release: r
infra:
  postgres: {secret: t10-postgres}
  livekit: {url: wss://lk.example.com}
expose:
  kubernetes: {domain: example.com, tls: ingress, components: ..}
`)
	if err != nil {
		t.Fatal(err)
	}
	if c.Infra.Postgres.Secret != "t10-postgres" || c.Infra.LiveKit.URL == "" || c.Expose.Kubernetes != "domain" || c.Expose.TLS != "ingress" || c.Expose.Components != "/" {
		t.Fatalf("%+v %+v", c.Infra, c.Expose)
	}
	if _, err := parse(t, "target: compose\nrelease: r\ninfra:\n  postgres: {url: a, secret: b}\n"); err == nil {
		t.Fatal("want an error for both url and secret")
	}
}

func TestReleaseDigest(t *testing.T) {
	d := strings.Repeat("ab", 32)
	c, err := parse(t, "target: compose\nrelease: r\nrelease_digest: "+strings.ToUpper(d)+"\n")
	if err != nil || c.ReleaseDigest != d {
		t.Fatalf("got %q, %v", c.ReleaseDigest, err)
	}
	if _, err := parse(t, "target: compose\nrelease: r\nrelease_digest: abc\n"); err == nil || !strings.Contains(err.Error(), "release_digest") {
		t.Fatalf("short digest: %v", err)
	}
}

// The host's time zone comes from TZ, else from where /etc/localtime points.
func TestHostTimeZone(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "localtime")
	if err := os.Symlink("/var/db/timezone/zoneinfo/America/Chicago", link); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ tz, path, want string }{
		{":Asia/Tokyo", link, "Asia/Tokyo"},
		{"", link, "America/Chicago"},
		{"", filepath.Join(dir, "none"), ""},
		{"EST+5", filepath.Join(dir, "none"), ""},
	} {
		if got := hostTimeZone(c.tz, c.path); got != c.want {
			t.Errorf("%q %s: %q, want %q", c.tz, c.path, got, c.want)
		}
	}
}
