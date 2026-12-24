// Package catalog reads module files: what each part of t10 runs, needs, links
// to, takes as settings and provides. Module files are data; nothing here knows
// a module by name except core, which every other module needs.
package catalog

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Core is the module every deployment runs and every other module needs.
const Core = "core"

// Module is one module file.
type Module struct {
	ID          string                `yaml:"id"`
	Title       string                `yaml:"title"`
	Summary     string                `yaml:"summary"`
	Requires    []string              `yaml:"requires"`
	Order       int                   `yaml:"order"`    // position in rendered output; lower first, then id
	Profiles    []string              `yaml:"profiles"` // the profiles (standard, full) that turn it on, for `init`
	Settings    yaml.Node             `yaml:"settings"`
	Database    []string              `yaml:"databases"`
	Secrets     map[string]SecretSpec `yaml:"secrets"`
	Accounts    []Account             `yaml:"accounts"`
	Provides    Provides              `yaml:"provides"`
	Services    yaml.Node             `yaml:"services"` // ordered map of name to Service
	Links       []Link                `yaml:"links"`
	Acknowledge map[string]Ack        `yaml:"acknowledge"` // per target
	Notes       []string              `yaml:"notes"`
	Compose     ComposePart           `yaml:"compose"`
	Kubernetes  KubePart              `yaml:"kubernetes"`

	File     string              `yaml:"-"` // where it was read from
	Dir      fs.FS               `yaml:"-"` // its directory, for files it names
	settings []Setting           `yaml:"-"`
	services []NamedService      `yaml:"-"`
	svcIndex map[string]*Service `yaml:"-"`
}

// Setting is one setting a module takes.
type Setting struct {
	Name         string            `yaml:"-"`
	Type         string            `yaml:"type"` // string, number, boolean, enum, list, json, secret
	Values       []string          `yaml:"values"`
	Default      any               `yaml:"default"`
	Required     bool              `yaml:"required"`
	RequiredWhen map[string]string `yaml:"required_when"` // another setting's value, or target: <target>
	Targets      []string          `yaml:"targets"`       // the targets it applies to; all when empty
	Doc          string            `yaml:"doc"`
}

// SecretSpec is a secret a module makes for itself.
type SecretSpec struct {
	Shape string `yaml:"shape"` // hex, base64, password, totp, signing-key, livekit-key, livekit-secret, token
	Dev   string `yaml:"dev"`   // the fixed value in local mode
	Size  int    `yaml:"size"`  // bytes, for hex, base64 and token
	// Public: made once and kept like a secret, but not secret, so it may be
	// written in the output, as LiveKit's API key (a key's name) is.
	Public bool `yaml:"public"`
	// Where a cluster whose workloads keep their own Secrets (infra.secrets:
	// existing) holds it, for workloads other than its owner.
	Kube *SecretRef `yaml:"kubernetes"`
}

// SecretRef is a key of a Kubernetes Secret.
type SecretRef struct {
	Secret string `yaml:"secret"`
	Key    string `yaml:"key"`
}

// Account is a service account auth setup creates, with its secret.
type Account struct {
	SeedEnv string `yaml:"seed_env"`
	Secret  string `yaml:"secret"`
}

// Provides is what a module adds to the collections other services read.
type Provides struct {
	Workbench   *Workbench  `yaml:"workbench"`
	MCP         []MCP       `yaml:"mcp"`
	Harness     *Harness    `yaml:"harness"`
	Clients     []yaml.Node `yaml:"clients"`  // clients.yaml clients, as written there, with references
	Runtimes    []Runtime   `yaml:"runtimes"` // clients.yaml runtimes
	Permissions []string    `yaml:"permissions"`
	Agents      []yaml.Node `yaml:"agents"` // extra agents in the routes catalog, as JSON-shaped YAML
	Model       *Endpoint   `yaml:"model"`  // where harnesses send model calls, and its audience
	Router      *Endpoint   `yaml:"router"` // what routes clients' agent calls to harnesses
	Tools       *Endpoint   `yaml:"tools"`  // the tool gateway harnesses reach MCP servers through
	// RuntimeAudiences adds audiences to another module's runtime, by runtime name.
	RuntimeAudiences map[string][]string `yaml:"runtime_audiences"`
	// Lists adds entries to named lists other modules' settings read as
	// {list:name}, such as a reader's account on audit_readers.
	Lists map[string][]string `yaml:"lists"`
}

// Endpoint is a service other services reach, with the audience its tokens need.
type Endpoint struct {
	Service  string `yaml:"service"`
	Path     string `yaml:"path"`
	Audience string `yaml:"audience"`
}

// Workbench is a module the workbench shows.
type Workbench struct {
	ID      string `yaml:"id"`
	Service string `yaml:"service"`
}

// MCP is an MCP server harnesses can use.
type MCP struct {
	Server   string   `yaml:"server"`
	Service  string   `yaml:"service"`
	Path     string   `yaml:"path"`
	Audience string   `yaml:"audience"`
	Actions  []string `yaml:"actions"`
	ViaTools string   `yaml:"via_tools"` // path: /mcp/<server> on ai-gateway-tools; modules: /mcp/modules
	Module   bool     `yaml:"module"`    // listed in TOOL_MODULE_SERVERS
}

// Harness is an agent runtime: an agent, its pool and replica, and what it uses.
type Harness struct {
	Agent    string    `yaml:"agent"`
	Instance string    `yaml:"instance"`
	Service  string    `yaml:"service"`
	Path     string    `yaml:"path"`
	Audience string    `yaml:"audience"`
	Actions  []string  `yaml:"actions"` // its own, before the MCP servers it uses
	Uses     []string  `yaml:"uses"`    // MCP servers, in order
	Pool     yaml.Node `yaml:"pool"`    // the routes catalog's pool, without replicas
	Entry    yaml.Node `yaml:"entry"`   // the routes catalog's agent
	Default  bool      `yaml:"default"` // the catalog's default_agent
	Runtime  yaml.Node `yaml:"runtime"` // extra keys on its clients.yaml runtime, such as optional
	// Pods is how many replicas its StatefulSet runs on a cluster, each a
	// replica named after its pod (<name>-0, <name>-1), as session IDs carry it.
	Pods int `yaml:"pods"`
	// WithTools holds pool and entry keys added when a tool gateway is on, such
	// as tools_via_gateway, for a harness that reaches its tools through it
	// only then.
	WithTools struct {
		Pool  yaml.Node `yaml:"pool"`
		Entry yaml.Node `yaml:"entry"`
	} `yaml:"with_tools"`
}

// Runtime is a clients.yaml runtime that isn't a harness.
type Runtime struct {
	Name string `yaml:"name"`
	// Of: harnesses, the union of every harness that is on; gateway-agent adds
	// ai-gateway's own audience; static, Actions and Audiences as written.
	Of        string    `yaml:"of"`
	Actions   []string  `yaml:"actions"`
	Audiences []string  `yaml:"audiences"`
	Extra     yaml.Node `yaml:"extra"`   // other keys, such as voice or optional
	Exclude   []string  `yaml:"exclude"` // actions left out of the union
	Router    bool      `yaml:"router"`  // the router's audience comes first, when there is one
	Comment   string    `yaml:"comment"` // written above the entry
}

// Service is a workload a module runs.
type Service struct {
	Image       string            `yaml:"image"`      // a name in the release
	ImageFrom   string            `yaml:"image_from"` // or this module setting names the image, for one no public release pins
	Port        int               `yaml:"port"`       // its port in Compose
	KubePort    int               `yaml:"kube_port"`  // its Service's port in Kubernetes
	HostPort    int               `yaml:"host_port"`  // published on bind at this plus port_offset, in local Compose
	PublicHost  string            `yaml:"public_host"`
	RequiredEnv []string          `yaml:"required_env"`
	Env         yaml.Node         `yaml:"env"`           // both targets
	EnvByMode   yaml.Node         `yaml:"env_by_mode"`   // mode: env, both targets
	EnvByTarget yaml.Node         `yaml:"env_by_target"` // target: env, for what only one target needs
	Compose     yaml.Node         `yaml:"compose"`       // the rest of the Compose service
	OneShot     bool              `yaml:"one_shot"`
	Accounts    bool              `yaml:"accounts"`  // gets every account's secret: auth setup
	NoOffset    bool              `yaml:"no_offset"` // host_port is published as is
	Infra       string            `yaml:"infra"`     // runs only when this infra (postgres, livekit) is internal
	When        map[string]string `yaml:"when"`      // runs only when its module's settings have these values
	Kube        KubeRef           `yaml:"kubernetes"`
}

// NamedService is a service with its name, in file order.
type NamedService struct {
	Name string
	*Service
}

// KubeRef is where a service's wired settings land on a cluster.
type KubeRef struct {
	Kind      string `yaml:"kind"` // Deployment, StatefulSet or Job
	Name      string `yaml:"name"`
	Container string `yaml:"container"`
	Skip      bool   `yaml:"skip"` // Compose only
}

// Link adds settings only when other modules are on too.
type Link struct {
	With    []string             `yaml:"with"`
	When    map[string]string    `yaml:"when"`    // this module's settings that must have these values
	Env     map[string]yaml.Node `yaml:"env"`     // service: env, both targets
	Compose map[string]yaml.Node `yaml:"compose"` // service: Compose keys; lists are appended, maps merged
	Note    string               `yaml:"note"`    // shown when a module in With is off
}

// Ack is a host access a module needs acknowledged on a target.
type Ack struct {
	Name       string `yaml:"name"`       // the value acknowledge must have
	Reason     string `yaml:"reason"`     // why
	Production string `yaml:"production"` // the setting that must also be true in production
}

// ComposePart is what a module adds to the Compose file besides its services.
type ComposePart struct {
	Volumes  yaml.Node `yaml:"volumes"`
	Networks yaml.Node `yaml:"networks"`
	Configs  yaml.Node `yaml:"configs"`
}

// KubePart is a module's Kustomize component and resources.
type KubePart struct {
	Resources  []string          `yaml:"resources"`  // kustomizations, relative to the components folder
	Components []string          `yaml:"components"` // Kustomize components, relative to the components folder
	Infra      map[string]string `yaml:"infra"`      // infra: a kustomization applied when that infra is internal
	Patches    []string          `yaml:"patches"`    // Kustomize patches, as written, for what env can't say (replicas, Service types)
	// OwnNamespaces says its manifests name every object's namespace, some
	// outside the deployment's (t10-sandbox's workspaces), so they're applied
	// as they are rather than moved into the deployment's namespace.
	OwnNamespaces bool `yaml:"own_namespaces"`
	// Files are rendered files written beside the overlay for a person to use,
	// such as agent-routes.json for agentctl import on a new cluster.
	Files []string `yaml:"files"`
}

// Catalog is every module, by id.
type Catalog struct {
	Modules map[string]*Module
	order   []string
}

var idRe = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// Load reads every *.yaml directly in each directory, in order. A module id
// that two files share is an error naming both.
func Load(dirs ...fs.FS) (*Catalog, error) {
	c := &Catalog{Modules: map[string]*Module{}}
	for _, dir := range dirs {
		if err := c.add(dir); err != nil {
			return nil, err
		}
	}
	if _, ok := c.Modules[Core]; !ok {
		return nil, fmt.Errorf("catalog has no %s module", Core)
	}
	return c, c.validate()
}

// DirFS opens a module directory on disk, naming files by their real path.
func DirFS(dir string) fs.FS { return namedFS{os.DirFS(dir), dir} }

type namedFS struct {
	fs.FS
	name string
}

func fsName(f fs.FS) string {
	if n, ok := f.(namedFS); ok {
		return n.name
	}
	if s, ok := f.(interface{ Name() string }); ok {
		return s.Name()
	}
	return "modules"
}

func (c *Catalog) add(dir fs.FS) error {
	entries, err := fs.ReadDir(dir, ".")
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".yaml") {
			continue
		}
		data, err := fs.ReadFile(dir, e.Name())
		if err != nil {
			return err
		}
		file := path.Join(fsName(dir), e.Name())
		m, err := Parse(data, file)
		if err != nil {
			return err
		}
		m.Dir = dir
		if old, ok := c.Modules[m.ID]; ok {
			return fmt.Errorf("module %s is in both %s and %s", m.ID, old.File, m.File)
		}
		c.Modules[m.ID] = m
	}
	return nil
}

// Parse reads one module file strictly: an unknown key is an error.
func Parse(data []byte, file string) (*Module, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	m := &Module{File: file}
	if err := dec.Decode(m); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	if !idRe.MatchString(m.ID) {
		return nil, fmt.Errorf("%s: id %q: lower case letters, digits and dashes", file, m.ID)
	}
	if want := strings.TrimSuffix(filepath.Base(file), ".yaml"); m.ID != want {
		return nil, fmt.Errorf("%s: id %q, want %q, the file's name", file, m.ID, want)
	}
	if err := m.index(); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return m, nil
}

var settingTypes = map[string]bool{"string": true, "number": true, "boolean": true, "enum": true, "list": true, "json": true, "secret": true}

func (m *Module) index() error {
	if m.Settings.Kind != 0 {
		if m.Settings.Kind != yaml.MappingNode {
			return fmt.Errorf("settings: want a map")
		}
		for i := 0; i < len(m.Settings.Content); i += 2 {
			k, v := m.Settings.Content[i], m.Settings.Content[i+1]
			var s Setting
			dec := v
			if err := strictDecode(dec, &s); err != nil {
				return fmt.Errorf("settings.%s: %w", k.Value, err)
			}
			s.Name = k.Value
			if s.Type == "" {
				s.Type = "string"
				if len(s.Values) > 0 {
					s.Type = "enum"
				}
			}
			if !settingTypes[s.Type] {
				return fmt.Errorf("settings.%s: type %q", k.Value, s.Type)
			}
			if s.Type == "enum" && len(s.Values) == 0 {
				return fmt.Errorf("settings.%s: an enum needs values", k.Value)
			}
			m.settings = append(m.settings, s)
		}
	}
	m.svcIndex = map[string]*Service{}
	if m.Services.Kind != 0 {
		if m.Services.Kind != yaml.MappingNode {
			return fmt.Errorf("services: want a map")
		}
		for i := 0; i < len(m.Services.Content); i += 2 {
			k, v := m.Services.Content[i], m.Services.Content[i+1]
			s := &Service{}
			if err := strictDecode(v, s); err != nil {
				return fmt.Errorf("services.%s: %w", k.Value, err)
			}
			if s.Kube.Name == "" {
				s.Kube.Name = k.Value
			}
			if s.Kube.Container == "" {
				s.Kube.Container = k.Value
			}
			if s.Kube.Kind == "" {
				s.Kube.Kind = "Deployment"
			}
			if s.KubePort == 0 {
				s.KubePort = s.Port
			}
			m.services = append(m.services, NamedService{k.Value, s})
			m.svcIndex[k.Value] = s
		}
	}
	return nil
}

func strictDecode(n *yaml.Node, v any) error {
	out, err := yaml.Marshal(n)
	if err != nil {
		return err
	}
	dec := yaml.NewDecoder(bytes.NewReader(out))
	dec.KnownFields(true)
	return dec.Decode(v)
}

// AppliesTo says whether a setting is used on a target.
func (s Setting) AppliesTo(target string) bool {
	if len(s.Targets) == 0 {
		return true
	}
	for _, t := range s.Targets {
		if t == target {
			return true
		}
	}
	return false
}

// SettingList returns the module's settings in file order.
func (m *Module) SettingList() []Setting { return m.settings }

// Setting returns one setting.
func (m *Module) Setting(name string) (Setting, bool) {
	for _, s := range m.settings {
		if s.Name == name {
			return s, true
		}
	}
	return Setting{}, false
}

// ServiceList returns the module's services in file order.
func (m *Module) ServiceList() []NamedService { return m.services }

// Service returns one of the module's services.
func (m *Module) Service(name string) *Service { return m.svcIndex[name] }

// Needs is what the module requires, with core for every module but core.
func (m *Module) Needs() []string {
	if m.ID == Core {
		return nil
	}
	out := []string{Core}
	for _, r := range m.Requires {
		if r != Core {
			out = append(out, r)
		}
	}
	return out
}

func (c *Catalog) validate() error {
	owner := map[string]string{}
	servers := map[string]string{}
	for _, id := range c.IDs() {
		m := c.Modules[id]
		for _, r := range m.Requires {
			if _, ok := c.Modules[r]; !ok {
				return fmt.Errorf("%s: requires %s, which no module file defines", m.File, r)
			}
		}
		for _, l := range m.Links {
			for _, w := range l.With {
				if _, ok := c.Modules[w]; !ok {
					return fmt.Errorf("%s: links with %s, which no module file defines", m.File, w)
				}
			}
		}
		for _, s := range m.services {
			if o, ok := owner[s.Name]; ok {
				return fmt.Errorf("service %s is in both %s and %s", s.Name, c.Modules[o].File, m.File)
			}
			owner[s.Name] = id
		}
		for _, mcp := range m.Provides.MCP {
			if o, ok := servers[mcp.Server]; ok {
				return fmt.Errorf("MCP server %s is in both %s and %s", mcp.Server, c.Modules[o].File, m.File)
			}
			servers[mcp.Server] = id
		}
	}
	// No cycle among hard needs.
	state := map[string]int{}
	var visit func(id string, trail []string) error
	visit = func(id string, trail []string) error {
		switch state[id] {
		case 1:
			return fmt.Errorf("modules need each other: %s", strings.Join(append(trail, id), " → "))
		case 2:
			return nil
		}
		state[id] = 1
		for _, r := range c.Modules[id].Needs() {
			if err := visit(r, append(trail, id)); err != nil {
				return err
			}
		}
		state[id] = 2
		return nil
	}
	for _, id := range c.IDs() {
		if err := visit(id, nil); err != nil {
			return err
		}
	}
	return nil
}

// IDs returns every module id: core first, then by order and id.
func (c *Catalog) IDs() []string {
	if c.order != nil {
		return c.order
	}
	ids := make([]string, 0, len(c.Modules))
	for id := range c.Modules {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		a, b := c.Modules[ids[i]], c.Modules[ids[j]]
		if (a.ID == Core) != (b.ID == Core) {
			return a.ID == Core
		}
		if a.Order != b.Order {
			return a.Order < b.Order
		}
		return a.ID < b.ID
	})
	c.order = ids
	return ids
}

// ServiceOwner returns the module that runs a service.
func (c *Catalog) ServiceOwner(name string) *Module {
	for _, id := range c.IDs() {
		if c.Modules[id].Service(name) != nil {
			return c.Modules[id]
		}
	}
	return nil
}
