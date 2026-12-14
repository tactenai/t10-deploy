package wire

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"t10-deploy/internal/catalog"
)

// File is a rendered file beside the deployment.
type File struct {
	Name   string
	Data   []byte
	Secret bool
}

// RenderFiles builds every file something referred to with {file:...}.
func (w *Wire) RenderFiles() ([]File, error) {
	var out []File
	for _, name := range sortedKeys(w.Files) {
		var data []byte
		var err error
		switch {
		case name == "clients.yaml":
			data, err = w.ClientsYAML()
		case name == "agent-routes.json":
			data, err = w.RoutesJSON()
		case name == "init-db.sql":
			data = w.InitDB()
		case name == "permissions":
			var files []File
			files, err = w.Permissions()
			out = append(out, files...)
			continue
		default:
			err = fmt.Errorf("no file %s to render", name)
		}
		if err != nil {
			return nil, err
		}
		out = append(out, File{Name: name, Data: data})
	}
	return out, nil
}

func sortedKeys(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

// InitDB is the SQL that creates every database the modules that are on use,
// when it's missing, so a volume made before a module was added gets it too.
func (w *Wire) InitDB() []byte {
	var quoted []string
	for _, d := range w.Databases() {
		quoted = append(quoted, "'"+d+"'")
	}
	return []byte(`-- Written by t10-deploy: the databases beside auth that the modules that are on
-- use, made when missing, so a volume made before a module was added gets it too.
SELECT format('CREATE DATABASE %I', name)
FROM unnest(array[` + strings.Join(quoted, ", ") + `]) AS name
WHERE NOT EXISTS (SELECT 1 FROM pg_database WHERE datname = name)
\gexec
`)
}

// ClientsYAML is auth-server's clients.yaml: the clients of the modules that
// are on, a runtime for each harness and each module runtime, and the tool
// gateway as the exchanger when it's on.
func (w *Wire) ClientsYAML() ([]byte, error) {
	root := mapping()
	root.HeadComment = "Written by t10-deploy from the modules that are on. Edit the module files or\nthe config, not this file."
	clients := &yaml.Node{Kind: yaml.SequenceNode}
	for _, m := range w.P.Modules() {
		for i := range m.Provides.Clients {
			n, err := w.resolveNode(m, deepCopy(&m.Provides.Clients[i]))
			if err != nil {
				return nil, err
			}
			if n != nil {
				clients.Content = append(clients.Content, n)
			}
		}
	}
	add(root, "clients", clients)

	runtimes := &yaml.Node{Kind: yaml.SequenceNode}
	tools := w.provided(func(p catalog.Provides) *catalog.Endpoint { return p.Tools })
	model := w.provided(func(p catalog.Provides) *catalog.Endpoint { return p.Model })
	for _, m := range w.P.Modules() {
		// Module runtimes that aren't harnesses: the union of every harness that is on.
		for _, rt := range m.Provides.Runtimes {
			n := mapping()
			n.HeadComment = rt.Comment
			add(n, "name", scalar(rt.Name))
			copyKeys(n, &rt.Extra)
			actions, audiences := w.runtimeGrant(rt)
			add(n, "actions", flow(actions))
			add(n, "audiences", flow(audiences))
			runtimes.Content = append(runtimes.Content, n)
		}
		if h := m.Provides.Harness; h != nil && w.Has(h.Service) {
			a, au := w.Grant(h)
			g := struct{ actions, audiences []string }{a, au}
			n := mapping()
			add(n, "name", scalar(h.Audience))
			copyKeys(n, &h.Runtime)
			add(n, "actions", flow(g.actions))
			add(n, "audiences", flow(g.audiences))
			if tools != nil {
				add(n, "tool_audience", scalar(tools.Audience))
			}
			if model != nil {
				add(n, "model_audience", scalar(model.Audience))
			}
			runtimes.Content = append(runtimes.Content, n)
		}
	}
	add(root, "runtimes", runtimes)
	if tools != nil {
		add(root, "exchangers", flow([]string{tools.Audience}))
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(root); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// runtimeGrant is a module runtime's actions and audiences: as written, or,
// for of: harnesses, the union of every harness that is on, less what it
// excludes; then what other modules add to it.
func (w *Wire) runtimeGrant(rt catalog.Runtime) (actions, audiences []string) {
	actions, audiences = rt.Actions, rt.Audiences
	if rt.Of == "harnesses" {
		actions, audiences = nil, nil
		router := w.provided(func(p catalog.Provides) *catalog.Endpoint { return p.Router })
		if rt.Router && router != nil && w.Has(router.Service) {
			audiences = append(audiences, router.Audience)
		}
		for _, h := range w.Harnesses() {
			audiences = appendNew(audiences, h.Audience)
		}
		for _, h := range w.Harnesses() {
			a, au := w.Grant(h)
			actions = appendNew(actions, a...)
			audiences = appendNew(audiences, au...)
		}
		actions = without(actions, rt.Exclude)
	}
	return actions, appendNew(append([]string{}, audiences...), w.runtimeAudiences(rt.Name)...)
}

// RuntimeGrant is a module runtime's actions and audiences, by name.
func (w *Wire) RuntimeGrant(name string) (actions, audiences []string, err error) {
	for _, m := range w.P.Modules() {
		for _, rt := range m.Provides.Runtimes {
			if rt.Name == name {
				a, au := w.runtimeGrant(rt)
				return a, au, nil
			}
		}
	}
	return nil, nil, fmt.Errorf("no runtime %s is on", name)
}

func (w *Wire) runtimeAudiences(name string) []string {
	var out []string
	for _, m := range w.P.Modules() {
		out = append(out, m.Provides.RuntimeAudiences[name]...)
	}
	return out
}

func without(list, drop []string) []string {
	var out []string
	for _, l := range list {
		keep := true
		for _, d := range drop {
			if l == d {
				keep = false
			}
		}
		if keep {
			out = append(out, l)
		}
	}
	return out
}

// RoutesJSON is the first routing configuration t10-agent-control imports: a
// pool and an agent for each harness that is on, and the agents modules add.
func (w *Wire) RoutesJSON() ([]byte, error) {
	pools, agents := mapping(), mapping()
	def := ""
	tools := w.provided(func(p catalog.Provides) *catalog.Endpoint { return p.Tools }) != nil
	for _, m := range w.P.Modules() {
		if h := m.Provides.Harness; h != nil && w.Has(h.Service) {
			u, _, err := w.url(h.Service)
			if err != nil {
				return nil, err
			}
			pool := deepCopy(&h.Pool)
			if pool.Kind == 0 {
				pool = mapping()
			}
			_ = u
			replicas := mapping()
			for _, r := range w.Replicas(h) {
				add(replicas, r[0], scalar(r[1]))
			}
			if tools {
				mergeKeys(pool, &h.WithTools.Pool)
			}
			setKey(pool, "replicas", replicas)
			add(pools, h.Agent, pool)
			entry := deepCopy(&h.Entry)
			if entry.Kind == 0 {
				entry = mapping()
			}
			if tools {
				mergeKeys(entry, &h.WithTools.Entry)
			}
			add(agents, h.Agent, entry)
			if h.Default || def == "" {
				if h.Default {
					def = h.Agent
				}
			}
		}
		for i := range m.Provides.Agents {
			a := &m.Provides.Agents[i]
			if a.Kind != yaml.MappingNode || len(a.Content) < 2 {
				return nil, fmt.Errorf("%s: provides.agents: want one-key maps of agent id to entry", m.File)
			}
			add(agents, a.Content[0].Value, deepCopy(a.Content[1]))
		}
	}
	root := mapping()
	add(root, "revision", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: "1"})
	add(root, "pools", pools)
	add(root, "agents", agents)
	if def != "" {
		add(root, "default_agent", scalar(def))
	}
	var buf bytes.Buffer
	if err := writeJSON(&buf, root, ""); err != nil {
		return nil, err
	}
	buf.WriteByte('\n')
	return buf.Bytes(), nil
}

// mergeKeys sets each of extra's keys on n, merging maps into maps, so
// with_tools can add one key under tenant_agents.
func mergeKeys(n, extra *yaml.Node) {
	if extra.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(extra.Content); i += 2 {
		key, value := extra.Content[i].Value, extra.Content[i+1]
		if value.Kind == yaml.MappingNode {
			if have := valueOf(n, key); have != nil && have.Kind == yaml.MappingNode {
				mergeKeys(have, value)
				continue
			}
		}
		setKey(n, key, deepCopy(value))
	}
}

func valueOf(n *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

// writeJSON writes a YAML node as JSON with one space of indent, keeping key order.
func writeJSON(b *bytes.Buffer, n *yaml.Node, indent string) error {
	in := indent + " "
	switch n.Kind {
	case yaml.MappingNode:
		if len(n.Content) == 0 {
			b.WriteString("{}")
			return nil
		}
		b.WriteString("{\n")
		for i := 0; i < len(n.Content); i += 2 {
			key, _ := json.Marshal(n.Content[i].Value)
			b.WriteString(in)
			b.Write(key)
			b.WriteString(": ")
			if err := writeJSON(b, n.Content[i+1], in); err != nil {
				return err
			}
			if i+2 < len(n.Content) {
				b.WriteByte(',')
			}
			b.WriteByte('\n')
		}
		b.WriteString(indent + "}")
	case yaml.SequenceNode:
		if len(n.Content) == 0 {
			b.WriteString("[]")
			return nil
		}
		b.WriteString("[\n")
		for i, c := range n.Content {
			b.WriteString(in)
			if err := writeJSON(b, c, in); err != nil {
				return err
			}
			if i+1 < len(n.Content) {
				b.WriteByte(',')
			}
			b.WriteByte('\n')
		}
		b.WriteString(indent + "]")
	case yaml.ScalarNode:
		switch n.Tag {
		case "!!bool", "!!int", "!!float", "!!null":
			if n.Tag == "!!null" {
				b.WriteString("null")
			} else {
				b.WriteString(n.Value)
			}
		default:
			s, _ := json.Marshal(n.Value)
			b.Write(s)
		}
	case yaml.AliasNode:
		return writeJSON(b, n.Alias, indent)
	default:
		return fmt.Errorf("can't write node kind %d as JSON", n.Kind)
	}
	return nil
}

// Permissions copies the permission catalog files of the modules that are on.
func (w *Wire) Permissions() ([]File, error) {
	var out []File
	for _, m := range w.P.Modules() {
		for _, p := range m.Provides.Permissions {
			data, err := fs.ReadFile(m.Dir, p)
			if err != nil {
				return nil, fmt.Errorf("%s: permissions %s: %w", m.File, p, err)
			}
			out = append(out, File{Name: "permissions/" + path.Base(p), Data: data})
		}
	}
	return out, nil
}

// resolveNode resolves every scalar in a copy of a node. A scalar that names
// something absent drops its map entry or list item; a whole node that does
// returns nil.
func (w *Wire) resolveNode(m *catalog.Module, n *yaml.Node) (*yaml.Node, error) {
	switch n.Kind {
	case yaml.ScalarNode:
		if !strings.Contains(n.Value, "{") {
			return n, nil
		}
		v, err := w.Resolve(m, n.Value)
		if err != nil {
			return nil, err
		}
		if v.Absent {
			return nil, nil
		}
		whole := refRe.FindStringIndex(n.Value)
		single := whole != nil && whole[0] == 0 && whole[1] == len(n.Value)
		n.Value = v.Text
		n.Tag = "!!str"
		// A value that is one reference to a whole number stays a number, as
		// Compose wants for replicas and ports.
		if _, err := strconv.Atoi(v.Text); single && err == nil {
			n.Tag, n.Style = "!!int", 0
		}
		return n, nil
	case yaml.MappingNode:
		var kept []*yaml.Node
		for i := 0; i < len(n.Content); i += 2 {
			v, err := w.resolveNode(m, n.Content[i+1])
			if err != nil {
				return nil, err
			}
			if v != nil {
				kept = append(kept, n.Content[i], v)
			}
		}
		n.Content = kept
		return n, nil
	case yaml.SequenceNode:
		var kept []*yaml.Node
		for _, c := range n.Content {
			v, err := w.resolveNode(m, c)
			if err != nil {
				return nil, err
			}
			if v != nil {
				kept = append(kept, v)
			}
		}
		n.Content = kept
		return n, nil
	}
	return n, nil
}

// ResolveNode resolves a copy of a module's node.
func (w *Wire) ResolveNode(m *catalog.Module, n *yaml.Node) (*yaml.Node, error) {
	if n == nil || n.Kind == 0 {
		return nil, nil
	}
	return w.resolveNode(m, deepCopy(n))
}

func deepCopy(n *yaml.Node) *yaml.Node {
	if n == nil {
		return nil
	}
	c := *n
	if n.Kind == yaml.DocumentNode && len(n.Content) == 1 {
		return deepCopy(n.Content[0])
	}
	c.Content = make([]*yaml.Node, len(n.Content))
	for i, k := range n.Content {
		c.Content[i] = deepCopy(k)
	}
	return &c
}

// DeepCopy copies a node and everything under it.
func DeepCopy(n *yaml.Node) *yaml.Node { return deepCopy(n) }

func mapping() *yaml.Node { return &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"} }

func scalar(v string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v} }

func flow(items []string) *yaml.Node {
	n := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Style: yaml.FlowStyle}
	for _, it := range items {
		n.Content = append(n.Content, scalar(it))
	}
	return n
}

func add(m *yaml.Node, key string, v *yaml.Node) {
	m.Content = append(m.Content, scalar(key), v)
}

func setKey(m *yaml.Node, key string, v *yaml.Node) {
	for i := 0; i < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			m.Content[i+1] = v
			return
		}
	}
	add(m, key, v)
}

func copyKeys(dst, src *yaml.Node) {
	if src.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i < len(src.Content); i += 2 {
		dst.Content = append(dst.Content, deepCopy(src.Content[i]), deepCopy(src.Content[i+1]))
	}
}

// Itoa is strconv.Itoa, for renderers.
func Itoa(n int) string { return strconv.Itoa(n) }
