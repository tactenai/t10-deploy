// Package plan works out what a config runs: the modules that are on and why,
// their settings with defaults, and every check that must pass before anything
// is written or started.
package plan

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"t10-deploy/internal/catalog"
	"t10-deploy/internal/config"
	"t10-deploy/internal/release"
)

// Plan is a checked config.
type Plan struct {
	Config   *config.Config
	Catalog  *catalog.Catalog
	Release  *release.Release
	On       []string                  // module ids, in catalog order
	Reasons  map[string]string         // id: "asked" or "needed by <id>"
	Settings map[string]map[string]any // id: setting: value, with defaults
	Notes    []string
	Warnings []string
	Errors   []string
	on       map[string]bool
}

// IsOn says whether a module is on.
func (p *Plan) IsOn(id string) bool { return p.on[id] }

// OK says whether the plan has no error.
func (p *Plan) OK() bool { return len(p.Errors) == 0 }

// Modules returns the modules that are on, in catalog order.
func (p *Plan) Modules() []*catalog.Module {
	out := make([]*catalog.Module, 0, len(p.On))
	for _, id := range p.On {
		out = append(out, p.Catalog.Modules[id])
	}
	return out
}

// ImageUsed says whether a module that is on runs this release image.
func (p *Plan) ImageUsed(name string) bool {
	for _, m := range p.Modules() {
		for _, s := range m.ServiceList() {
			if s.Image == name {
				return true
			}
		}
	}
	return false
}

// AddError records an error found after the plan was made.
func (p *Plan) AddError(format string, a ...any) { p.errorf(format, a...) }

func (p *Plan) errorf(format string, a ...any) {
	p.Errors = append(p.Errors, fmt.Sprintf(format, a...))
}
func (p *Plan) warnf(format string, a ...any) {
	p.Warnings = append(p.Warnings, fmt.Sprintf(format, a...))
}
func (p *Plan) notef(format string, a ...any) { p.Notes = append(p.Notes, fmt.Sprintf(format, a...)) }

// Make checks a config against a catalog and a release. It never fails outright:
// every problem it finds is in Errors, so they can all be shown at once.
func Make(c *config.Config, cat *catalog.Catalog, rel *release.Release) *Plan {
	p := &Plan{Config: c, Catalog: cat, Release: rel, Reasons: map[string]string{}, Settings: map[string]map[string]any{}, on: map[string]bool{}}
	p.resolve()
	if !p.OK() {
		return p
	}
	for _, m := range p.Modules() {
		p.checkSettings(m)
		p.checkAcknowledged(m)
		p.checkImages(m)
	}
	p.checkLinks()
	p.checkTarget()
	return p
}

func (p *Plan) resolve() {
	c, cat := p.Config, p.Catalog
	off := map[string]bool{}
	var queue []string
	for _, ch := range c.Modules {
		if _, ok := cat.Modules[ch.ID]; !ok {
			msg := fmt.Sprintf("modules.%s: no such module", ch.ID)
			if s := config.Suggest(ch.ID, cat.IDs()); s != "" {
				msg += fmt.Sprintf("; did you mean %s?", s)
			} else {
				msg += "; known: " + strings.Join(cat.IDs(), ", ")
			}
			p.errorf("%s", msg)
			continue
		}
		if !ch.On {
			if ch.ID == catalog.Core {
				p.errorf("modules.core: core always runs; it can't be off")
			}
			off[ch.ID] = true
			continue
		}
		if !p.on[ch.ID] {
			p.on[ch.ID] = true
			p.Reasons[ch.ID] = "asked"
			queue = append(queue, ch.ID)
		}
	}
	if !p.on[catalog.Core] {
		p.on[catalog.Core] = true
		p.Reasons[catalog.Core] = "always on"
		queue = append([]string{catalog.Core}, queue...)
	}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		for _, need := range cat.Modules[id].Needs() {
			if off[need] && need != catalog.Core {
				p.errorf("modules.%s: %s needs %s, which is turned off", need, id, need)
				continue
			}
			if !p.on[need] {
				p.on[need] = true
				p.Reasons[need] = "needed by " + id
				queue = append(queue, need)
			}
		}
	}
	for _, id := range cat.IDs() {
		if p.on[id] {
			p.On = append(p.On, id)
		}
	}
}

func (p *Plan) checkSettings(m *catalog.Module) {
	ch, _ := p.Config.Choice(m.ID)
	given := ch.Settings
	values := map[string]any{}
	var known []string
	for _, s := range m.SettingList() {
		known = append(known, s.Name)
	}
	for k := range given {
		if _, ok := m.Setting(k); !ok {
			msg := fmt.Sprintf("modules.%s.%s: %s has no such setting", m.ID, k, m.ID)
			if s := config.Suggest(k, known); s != "" {
				msg += fmt.Sprintf("; did you mean %s?", s)
			} else if len(known) > 0 {
				msg += "; it takes " + strings.Join(known, ", ")
			} else {
				msg += "; it takes none"
			}
			p.errorf("%s", msg)
		}
	}
	for _, s := range m.SettingList() {
		path := fmt.Sprintf("modules.%s.%s", m.ID, s.Name)
		if !s.AppliesTo(p.Config.Target) {
			if _, set := given[s.Name]; set {
				p.warnf("%s is only for %s; %s ignores it", path, strings.Join(s.Targets, ", "), p.Config.Target)
			}
			continue
		}
		v, ok := given[s.Name]
		if !ok && s.Default != nil {
			v, ok = s.Default, true
		}
		if ok {
			if err := checkType(s, v); err != "" {
				p.errorf("%s: %s", path, err)
				continue
			}
			values[s.Name] = normalize(s, v)
		}
	}
	// Required, and required when: checked after every value is known.
	for _, s := range m.SettingList() {
		if !s.AppliesTo(p.Config.Target) {
			continue
		}
		path := fmt.Sprintf("modules.%s.%s", m.ID, s.Name)
		need, why := s.Required, "is required"
		if len(s.RequiredWhen) > 0 {
			need, why = true, ""
			var conds []string
			for k, want := range s.RequiredWhen {
				got := ""
				if k == "target" {
					got = p.Config.Target
				} else if k == "mode" {
					got = p.Config.Mode
				} else {
					got = fmt.Sprint(values[k])
				}
				if got != want {
					need = false
				}
				conds = append(conds, fmt.Sprintf("%s is %s", k, want))
			}
			sort.Strings(conds)
			why = "is required when " + strings.Join(conds, " and ")
		}
		v, ok := values[s.Name]
		if need && (!ok || fmt.Sprint(v) == "") {
			p.errorf("%s %s", path, why)
			continue
		}
		if ok {
			p.checkRefs(m, s, path, fmt.Sprint(v))
		}
	}
	p.Settings[m.ID] = values
}

// checkRefs holds a setting's ${NAME} references to the environment, and keeps
// secrets out of the file.
func (p *Plan) checkRefs(m *catalog.Module, s catalog.Setting, path, v string) {
	refs := config.Refs(v)
	if s.Type == "secret" && v != "" && !config.IsRef(v) {
		p.errorf("%s is secret: write it as ${NAME} and set NAME in .env or the environment", path)
		return
	}
	for _, r := range refs {
		if val, ok := p.Config.Env[r.Name]; ok && val != "" {
			continue
		}
		switch {
		case r.HasDef:
		case r.Required != "" && p.Config.Target == "compose":
			p.warnf("%s: %s isn't set here; Compose will refuse to start until it is (%s)", path, r.Name, r.Required)
		default:
			p.errorf("%s: %s isn't set in .env or the environment, and %s needs it", path, r.Name, m.ID)
		}
	}
}

func checkType(s catalog.Setting, v any) string {
	str := fmt.Sprint(v)
	if sv, ok := v.(string); ok && config.IsRef(sv) {
		return "" // checked against the environment instead
	}
	switch s.Type {
	case "enum":
		for _, a := range s.Values {
			if str == a {
				return ""
			}
		}
		return fmt.Sprintf("%q: want one of %s", str, strings.Join(s.Values, ", "))
	case "boolean":
		switch v.(type) {
		case bool:
			return ""
		}
		if str == "on" || str == "off" {
			return ""
		}
		return fmt.Sprintf("%q: want true or false", str)
	case "number":
		if _, err := strconv.ParseFloat(str, 64); err != nil {
			return fmt.Sprintf("%q: want a number", str)
		}
	case "list":
		if _, ok := v.([]any); !ok {
			return "want a list"
		}
	case "json":
		switch x := v.(type) {
		case []any, map[string]any:
		case string:
			if x != "" && !json.Valid([]byte(x)) {
				return "want a list or map, or JSON text"
			}
		default:
			return "want a list or map, or JSON text"
		}
	}
	return ""
}

func normalize(s catalog.Setting, v any) any {
	if s.Type == "boolean" {
		switch v {
		case "on":
			return true
		case "off":
			return false
		}
	}
	if s.Type == "enum" {
		// YAML reads a bare off as false, and on as true.
		switch v {
		case false:
			return "off"
		case true:
			return "on"
		}
	}
	return v
}

func (p *Plan) checkAcknowledged(m *catalog.Module) {
	ack, ok := m.Acknowledge[p.Config.Target]
	if !ok {
		return
	}
	got := fmt.Sprint(p.Settings[m.ID]["acknowledge"])
	if got != ack.Name {
		p.errorf("modules.%s: %s; to run it anyway, set acknowledge: %s", m.ID, ack.Reason, ack.Name)
		return
	}
	if p.Config.Mode == "production" && ack.Production != "" && p.Settings[m.ID][ack.Production] != true {
		p.errorf("modules.%s: %s, which production refuses unless %s: true", m.ID, ack.Reason, ack.Production)
	}
}

func (p *Plan) checkImages(m *catalog.Module) {
	for _, s := range m.ServiceList() {
		if s.ImageFrom != "" {
			if v, _ := p.Setting(m.ID, s.ImageFrom); v == "" {
				p.errorf("modules.%s.%s: name the image %s runs", m.ID, s.ImageFrom, s.Name)
			}
			continue
		}
		if s.Image == "" {
			continue
		}
		if p.Config.Target == "kubernetes" && s.Kube.Skip {
			continue
		}
		if _, over := p.Config.Images[s.Image]; over {
			continue
		}
		if _, ok := p.Release.Image(s.Image); !ok {
			p.errorf("modules.%s: release %s has no %s image, which %s runs", m.ID, p.Release.Name, s.Image, s.Name)
		}
	}
}

func (p *Plan) checkLinks() {
	for _, m := range p.Modules() {
		for _, l := range m.Links {
			for _, w := range l.With {
				if !p.on[w] && l.Note != "" {
					p.notef("%s", l.Note)
					break
				}
			}
		}
		if h := m.Provides.Harness; h != nil {
			for _, server := range h.Uses {
				owner := p.serverOwner(server)
				if owner != nil && !p.on[owner.ID] {
					p.notef("%s has no %s tools: %s is off", h.Agent, server, owner.ID)
				}
			}
		}
	}
}

func (p *Plan) serverOwner(server string) *catalog.Module {
	for _, id := range p.Catalog.IDs() {
		for _, mcp := range p.Catalog.Modules[id].Provides.MCP {
			if mcp.Server == server {
				return p.Catalog.Modules[id]
			}
		}
	}
	return nil
}

func (p *Plan) checkTarget() {
	c := p.Config
	if c.Mode == "production" && c.Expose.Domain == "" && len(c.Expose.Public) == 0 {
		p.errorf("expose: production needs public addresses: give expose.domain, or expose.public for each published service")
	}
	if c.Target == "kubernetes" {
		if c.Expose.Components == "" && p.Release.Manifests == nil {
			p.errorf("expose.kubernetes.components: required on kubernetes: the folder holding the component repos' checkouts, or a release that names a manifests bundle (%s names none)", p.Release.Name)
		}
		if c.Mode == "production" && c.Infra.Postgres.Internal {
			p.warnf("infra.postgres: internal runs one Postgres pod on a volume, which isn't production-grade; give an existing Secret instead")
		}
	}
	if c.Target == "compose" && c.Infra.Secrets == "existing" {
		p.errorf("infra.secrets: existing is for a Kubernetes cluster whose workloads read their own Secrets")
	}
	if c.Target == "compose" && c.Infra.Postgres.Secret != "" {
		p.errorf("infra.postgres: a Secret is a Kubernetes object; on compose give url or internal")
	}
	if c.Infra.Postgres.URL != "" && !strings.Contains(c.Infra.Postgres.URL, "{db}") {
		p.errorf("infra.postgres.url: put {db} where each service's database name goes, such as ${PG}/{db}?sslmode=require")
	}
}

// Setting returns one module's setting as text.
func (p *Plan) Setting(id, name string) (string, bool) {
	v, ok := p.Settings[id][name]
	if !ok {
		return "", false
	}
	return fmt.Sprint(v), true
}
