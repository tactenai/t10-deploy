// Package config reads t10.yaml: what a deployment runs, and where. It checks
// the file's shape; whether the modules it names exist and their settings are
// right is the plan's job, which knows the catalog.
package config

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Targets and modes a config may name.
var (
	Targets = []string{"compose", "kubernetes"}
	Modes   = []string{"local", "production"}
)

// Config is one deployment.
type Config struct {
	Path          string // the file, as given
	Dir           string // its directory: .env and .t10/ are beside it
	Name          string // the deployment's name: the Compose project, the state directory
	Target        string
	Mode          string
	Release       string
	ReleaseDigest string // sha256 the release file must have; "" accepts any
	Namespace     string
	Infra         Infra
	Expose        Expose
	Images        map[string]string // image name: reference, in place of the release's pin
	LocalBuilds   bool              // run each pinned commit's local build, <name>:<commit>, as `make images` tags it
	Modules       []ModuleChoice    // in the file's order
	ModulePaths   []string          // absolute
	ModuleURLs    []ModuleURL       // module files by address, each with the digest it must have
	Env           map[string]string
}

// ModuleURL is a module_paths entry that names a file by address and sha256.
type ModuleURL struct {
	URL    string
	SHA256 string
	Line   int
}

// ModuleChoice is one entry under modules.
type ModuleChoice struct {
	ID       string
	On       bool
	Settings map[string]any
	Line     int
}

// Infra says what the deployment runs itself and what it is given.
type Infra struct {
	Postgres Endpoint
	LiveKit  Endpoint
	// Secrets is generated (t10-deploy makes and keeps them) or, on kubernetes,
	// existing: each workload already reads its secrets from its own Secret, as
	// a cluster set up by hand does, and the overlay sets none of them.
	Secrets string
}

// Endpoint is internal (run here), a URL, or the name of an existing Kubernetes Secret.
type Endpoint struct {
	Internal bool
	URL      string
	Secret   string
}

// Expose is how services are published, per target.
type Expose struct {
	Bind       string // compose: the address ports bind to
	PortOffset int    // compose: added to each service's base port
	Kubernetes string // kubernetes: loadbalancer or domain
	Domain     string // production on either target: services get https hosts under it
	TLS        string // kubernetes with a domain: edge (TLS ends before the cluster) or ingress
	NoIngress  bool   // kubernetes with a domain: render no Ingress; something else routes the hosts
	Public     map[string]string
	Components string // kubernetes: the folder holding the component repos' checkouts
}

// Error is a problem in the file, with where it is.
type Error struct {
	Path string // the key's path, such as modules.voice.stt
	Line int
	Msg  string
}

func (e *Error) Error() string {
	if e.Line > 0 {
		return fmt.Sprintf("line %d: %s: %s", e.Line, e.Path, e.Msg)
	}
	return fmt.Sprintf("%s: %s", e.Path, e.Msg)
}

// The keys each part of the file allows, and the values of its enums: the
// parser's own tables, which the published JSON Schema is made from.
var (
	InfraKeys      = []string{"postgres", "livekit", "secrets"}
	InfraSecrets   = []string{"generated", "existing"}
	EndpointKeys   = []string{"url", "secret"}
	ExposeKeys     = []string{"compose", "kubernetes", "domain", "public"}
	ExposeCompose  = []string{"bind", "port_offset"}
	ExposeKubeKeys = []string{"domain", "tls", "components", "ingress"}
	ExposeKubeMode = []string{"loadbalancer"}
	ExposeTLS      = []string{"edge", "ingress"}
	ModuleURLKeys  = []string{"url", "sha256"}
	TopKeys        = topKeys
)

var topKeys = []string{"name", "target", "mode", "release", "release_digest", "namespace", "infra", "expose", "images", "local_builds", "modules", "module_paths"}

// Load reads a config and the .env beside it. The process environment wins over .env.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	env, err := readDotEnv(filepath.Join(filepath.Dir(abs), ".env"))
	if err != nil {
		return nil, err
	}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	c, err := Parse(data, abs, env)
	if err != nil {
		return nil, err
	}
	// A local deployment runs on this machine, so its host's time zone is
	// this one's, for settings that default to it (sandbox's
	// browser_time_zone). A production one runs elsewhere, and gets none.
	if c.Mode == "local" && c.Env[HostTimeZone] == "" {
		c.Env[HostTimeZone] = hostTimeZone(c.Env["TZ"], "/etc/localtime")
		// And for Compose, which `up` starts with this process's environment
		// and which reads ${T10_HOST_TIME_ZONE} itself.
		_ = os.Setenv(HostTimeZone, c.Env[HostTimeZone])
	}
	return c, nil
}

// HostTimeZone names, in a local deployment, the time zone of the machine
// t10-deploy runs on, such as America/New_York, unless the environment
// sets it.
const HostTimeZone = "T10_HOST_TIME_ZONE"

var zoneName = regexp.MustCompile(`^[A-Za-z_]+(/[A-Za-z0-9_+-]+)*$`)

// hostTimeZone is TZ when it names a zone, else the zone the link at
// localtime points to (macOS and most Linux), else "".
func hostTimeZone(tz, localtime string) string {
	if tz = strings.TrimPrefix(tz, ":"); zoneName.MatchString(tz) {
		return tz
	}
	link, err := os.Readlink(localtime)
	if err != nil {
		return ""
	}
	if _, name, ok := strings.Cut(link, "zoneinfo/"); ok && zoneName.MatchString(name) {
		return name
	}
	return ""
}

// Parse reads a config from bytes. path names it in errors and fixes its directory.
func Parse(data []byte, path string, env map[string]string) (*Config, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s: want a mapping at the top", path)
	}
	c := &Config{
		Path: path, Dir: filepath.Dir(path), Env: env,
		Name: strings.ReplaceAll(strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)), ".", "-"),
		Mode: "local", Namespace: "t10",
		Infra:  Infra{Postgres: Endpoint{Internal: true}, LiveKit: Endpoint{Internal: true}, Secrets: "generated"},
		Expose: Expose{Bind: "127.0.0.1", PortOffset: 20000, Kubernetes: "loadbalancer", TLS: "edge"},
	}
	top := doc.Content[0]
	if err := checkKeys(top, "", topKeys); err != nil {
		return nil, err
	}
	for i := 0; i < len(top.Content); i += 2 {
		k, v := top.Content[i], top.Content[i+1]
		var err error
		switch k.Value {
		case "name":
			c.Name, err = scalar(v, "name")
		case "target":
			c.Target, err = enum(v, "target", Targets)
		case "mode":
			c.Mode, err = enum(v, "mode", Modes)
		case "release":
			c.Release, err = scalar(v, "release")
		case "release_digest":
			c.ReleaseDigest, err = scalar(v, "release_digest")
			c.ReleaseDigest = strings.ToLower(c.ReleaseDigest)
			if err == nil && !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(c.ReleaseDigest) {
				err = &Error{"release_digest", v.Line, "want a sha256 as 64 hex digits"}
			}
		case "namespace":
			c.Namespace, err = scalar(v, "namespace")
		case "infra":
			err = c.parseInfra(v)
		case "expose":
			err = c.parseExpose(v)
		case "modules":
			err = c.parseModules(v)
		case "local_builds":
			if err = v.Decode(&c.LocalBuilds); err != nil {
				err = &Error{"local_builds", v.Line, "want true or false"}
			}
		case "images":
			if err = v.Decode(&c.Images); err != nil {
				err = &Error{"images", v.Line, "want a map of image name to reference"}
			}
		case "module_paths":
			err = c.parseModulePaths(v)
		}
		if err != nil {
			return nil, err
		}
	}
	if c.Target == "" {
		return nil, &Error{"target", 0, "required: compose or kubernetes"}
	}
	if c.Release == "" {
		return nil, &Error{"release", 0, "required: a release in t10-deploy's releases/"}
	}
	if !regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`).MatchString(c.Name) {
		return nil, &Error{"name", 0, fmt.Sprintf("%q: lower case letters, digits and dashes", c.Name)}
	}
	return c, nil
}

func (c *Config) parseInfra(n *yaml.Node) error {
	if err := checkKeys(n, "infra", InfraKeys); err != nil {
		return err
	}
	for i := 0; i < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if k.Value == "secrets" {
			val, err := enum(v, "infra.secrets", InfraSecrets)
			if err != nil {
				return err
			}
			c.Infra.Secrets = val
			continue
		}
		e, err := endpoint(v, "infra."+k.Value)
		if err != nil {
			return err
		}
		if k.Value == "postgres" {
			c.Infra.Postgres = e
		} else {
			c.Infra.LiveKit = e
		}
	}
	return nil
}

func endpoint(n *yaml.Node, path string) (Endpoint, error) {
	if n.Kind == yaml.ScalarNode {
		if n.Value == "internal" {
			return Endpoint{Internal: true}, nil
		}
		return Endpoint{}, &Error{path, n.Line, fmt.Sprintf("%q: want internal, {url: ...} or {secret: ...}", n.Value)}
	}
	if err := checkKeys(n, path, EndpointKeys); err != nil {
		return Endpoint{}, err
	}
	var e Endpoint
	if err := n.Decode(&struct {
		URL    *string `yaml:"url"`
		Secret *string `yaml:"secret"`
	}{&e.URL, &e.Secret}); err != nil {
		return Endpoint{}, &Error{path, n.Line, err.Error()}
	}
	if (e.URL == "") == (e.Secret == "") {
		return Endpoint{}, &Error{path, n.Line, "give exactly one of url and secret"}
	}
	return e, nil
}

func (c *Config) parseExpose(n *yaml.Node) error {
	if err := checkKeys(n, "expose", ExposeKeys); err != nil {
		return err
	}
	explicitLB := false
	for i := 0; i < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		switch k.Value {
		case "domain":
			d, err := scalar(v, "expose.domain")
			if err != nil {
				return err
			}
			c.Expose.Domain = d
		case "public":
			if err := v.Decode(&c.Expose.Public); err != nil {
				return &Error{"expose.public", v.Line, "want a map of service to URL"}
			}
		case "compose":
			if err := checkKeys(v, "expose.compose", ExposeCompose); err != nil {
				return err
			}
			if err := v.Decode(&struct {
				Bind       *string `yaml:"bind"`
				PortOffset *int    `yaml:"port_offset"`
			}{&c.Expose.Bind, &c.Expose.PortOffset}); err != nil {
				return &Error{"expose.compose", v.Line, err.Error()}
			}
		case "kubernetes":
			if v.Kind == yaml.ScalarNode {
				m, err := enum(v, "expose.kubernetes", ExposeKubeMode)
				if err != nil {
					return err
				}
				c.Expose.Kubernetes = m
				explicitLB = true
				continue
			}
			if err := checkKeys(v, "expose.kubernetes", ExposeKubeKeys); err != nil {
				return err
			}
			var tls string
			ingress := true
			if err := v.Decode(&struct {
				Domain     *string `yaml:"domain"`
				TLS        *string `yaml:"tls"`
				Components *string `yaml:"components"`
				Ingress    *bool   `yaml:"ingress"`
			}{&c.Expose.Domain, &tls, &c.Expose.Components, &ingress}); err != nil {
				return &Error{"expose.kubernetes", v.Line, err.Error()}
			}
			if tls != "" {
				if tls != ExposeTLS[0] && tls != ExposeTLS[1] {
					return &Error{"expose.kubernetes.tls", v.Line, "edge or ingress"}
				}
				c.Expose.TLS = tls
			}
			c.Expose.NoIngress = !ingress
			if c.Expose.Domain != "" {
				c.Expose.Kubernetes = "domain"
			}
		}
	}
	// A domain gives each web service a host, on a cluster too, unless the
	// config asked for LoadBalancer Services by name.
	if c.Expose.Domain != "" && !explicitLB {
		c.Expose.Kubernetes = "domain"
	}
	if c.Expose.Components != "" && !filepath.IsAbs(c.Expose.Components) {
		c.Expose.Components = filepath.Clean(filepath.Join(c.Dir, c.Expose.Components))
	}
	return nil
}

func (c *Config) parseModules(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode && n.Tag == "!!null" {
		return nil
	}
	if n.Kind != yaml.MappingNode {
		return &Error{"modules", n.Line, "want a map of module to on, off or its settings"}
	}
	seen := map[string]bool{}
	for i := 0; i < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		path := "modules." + k.Value
		if seen[k.Value] {
			return &Error{path, k.Line, "listed twice"}
		}
		seen[k.Value] = true
		m := ModuleChoice{ID: k.Value, Line: k.Line}
		switch v.Kind {
		case yaml.ScalarNode:
			switch v.Value {
			case "on", "true", "yes":
				m.On = true
			case "off", "false", "no":
			default:
				return &Error{path, v.Line, fmt.Sprintf("%q: want on, off or a map of settings", v.Value)}
			}
		case yaml.MappingNode:
			m.On = true
			if err := v.Decode(&m.Settings); err != nil {
				return &Error{path, v.Line, err.Error()}
			}
		default:
			return &Error{path, v.Line, "want on, off or a map of settings"}
		}
		c.Modules = append(c.Modules, m)
	}
	return nil
}

func scalar(n *yaml.Node, path string) (string, error) {
	if n.Kind != yaml.ScalarNode || n.Value == "" {
		return "", &Error{path, n.Line, "want a value"}
	}
	return n.Value, nil
}

func enum(n *yaml.Node, path string, allowed []string) (string, error) {
	v, err := scalar(n, path)
	if err != nil {
		return "", err
	}
	for _, a := range allowed {
		if v == a {
			return v, nil
		}
	}
	return "", &Error{path, n.Line, fmt.Sprintf("%q: want one of %s", v, strings.Join(allowed, ", "))}
}

func checkKeys(n *yaml.Node, path string, allowed []string) error {
	if n.Kind != yaml.MappingNode {
		return &Error{orTop(path), n.Line, "want a mapping"}
	}
	for i := 0; i < len(n.Content); i += 2 {
		k := n.Content[i]
		ok := false
		for _, a := range allowed {
			if k.Value == a {
				ok = true
				break
			}
		}
		if !ok {
			full := k.Value
			if path != "" {
				full = path + "." + k.Value
			}
			msg := "unknown key"
			if s := Suggest(k.Value, allowed); s != "" {
				msg += fmt.Sprintf("; did you mean %s?", s)
			} else {
				msg += "; known: " + strings.Join(allowed, ", ")
			}
			return &Error{full, k.Line, msg}
		}
	}
	return nil
}

func orTop(p string) string {
	if p == "" {
		return "(top)"
	}
	return p
}

// Suggest names the closest of known to got, or nothing when none is close.
func Suggest(got string, known []string) string {
	best, bestD := "", 3
	for _, k := range known {
		if d := distance(got, k); d < bestD || (d == bestD && best != "" && k < best) {
			best, bestD = k, d
		}
	}
	if bestD > 2 || bestD >= len(got) {
		return ""
	}
	return best
}

// distance is the edit distance with adjacent swaps (Damerau, optimal string alignment).
func distance(a, b string) int {
	d := make([][]int, len(a)+1)
	for i := range d {
		d[i] = make([]int, len(b)+1)
		d[i][0] = i
	}
	for j := range d[0] {
		d[0][j] = j
	}
	for i := 1; i <= len(a); i++ {
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			d[i][j] = min(d[i-1][j]+1, d[i][j-1]+1, d[i-1][j-1]+cost)
			if i > 1 && j > 1 && a[i-1] == b[j-2] && a[i-2] == b[j-1] {
				d[i][j] = min(d[i][j], d[i-2][j-2]+1)
			}
		}
	}
	return d[len(a)][len(b)]
}

// readDotEnv reads KEY=VALUE lines, with optional quotes, as Compose does for simple files.
func readDotEnv(path string) (map[string]string, error) {
	env := map[string]string{}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return env, nil
	}
	if err != nil {
		return nil, err
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		} else if i := strings.Index(v, " #"); i >= 0 {
			v = strings.TrimSpace(v[:i])
		}
		env[strings.TrimSpace(k)] = v
	}
	return env, sc.Err()
}

// Choice returns the entry for a module, if the file names it.
func (c *Config) Choice(id string) (ModuleChoice, bool) {
	for _, m := range c.Modules {
		if m.ID == id {
			return m, true
		}
	}
	return ModuleChoice{}, false
}

// Ref is a ${NAME} reference in a setting, with Compose's default and required
// forms. A default may hold references itself: ${A:-${B:-x}}.
type Ref struct {
	Name     string
	Default  string
	HasDef   bool   // ${NAME:-default}
	Required string // ${NAME:?message}: checked when Compose starts
	start    int
	end      int
}

// parseRefs finds the top-level ${...} references in v, honouring nesting.
func parseRefs(v string) []Ref {
	var out []Ref
	for i := 0; i < len(v); i++ {
		if v[i] == '$' && i+1 < len(v) && v[i+1] == '$' {
			i++ // $$ is a literal $ in Compose
			continue
		}
		if v[i] != '$' || i+1 >= len(v) || v[i+1] != '{' {
			continue
		}
		j := i + 2
		for j < len(v) && (v[j] == '_' || v[j] >= 'A' && v[j] <= 'Z' || v[j] >= 'a' && v[j] <= 'z' || j > i+2 && v[j] >= '0' && v[j] <= '9') {
			j++
		}
		if j == i+2 || j >= len(v) {
			continue
		}
		r := Ref{Name: v[i+2 : j], start: i}
		if v[j] == '}' {
			r.end = j + 1
			out = append(out, r)
			i = j
			continue
		}
		if j+1 >= len(v) || v[j] != ':' || (v[j+1] != '-' && v[j+1] != '?') {
			continue
		}
		form := v[j+1]
		depth, k := 1, j+2
		for k < len(v) && depth > 0 {
			switch {
			case v[k] == '$' && k+1 < len(v) && v[k+1] == '{':
				depth++
				k++
			case v[k] == '}':
				depth--
			}
			k++
		}
		if depth != 0 {
			continue
		}
		body := v[j+2 : k-1]
		if form == '-' {
			r.Default, r.HasDef = body, true
		} else {
			r.Required = body
			if r.Required == "" {
				r.Required = "required"
			}
		}
		r.end = k
		out = append(out, r)
		i = k - 1
	}
	return out
}

// Refs lists the ${...} references in a value, outermost first, then those
// inside defaults.
func Refs(v string) []Ref {
	var out []Ref
	for _, r := range parseRefs(v) {
		out = append(out, r)
		if r.HasDef {
			for _, inner := range Refs(r.Default) {
				if !r.HasDef {
					break
				}
				inner.HasDef = true // a default applies: the inner one is optional too
				out = append(out, inner)
			}
		}
	}
	return out
}

// IsRef says whether a value is exactly one ${...} reference.
func IsRef(v string) bool {
	r := parseRefs(v)
	return len(r) == 1 && r[0].start == 0 && r[0].end == len(v)
}

// Expand replaces each ${...} with its value from the environment, or its default.
// A reference with neither expands to "" and is reported in missing.
func (c *Config) Expand(v string) (out string, missing []string) {
	var b strings.Builder
	last := 0
	for _, r := range parseRefs(v) {
		b.WriteString(v[last:r.start])
		last = r.end
		if val, ok := c.Env[r.Name]; ok && val != "" {
			b.WriteString(val)
			continue
		}
		if r.HasDef {
			d, m := c.Expand(r.Default)
			b.WriteString(d)
			missing = append(missing, m...)
			continue
		}
		missing = append(missing, r.Name)
	}
	b.WriteString(v[last:])
	return strings.ReplaceAll(b.String(), "$$", "$"), missing
}

// SortedIDs returns the ids of the modules the file names, sorted.
func (c *Config) SortedIDs() []string {
	ids := make([]string, 0, len(c.Modules))
	for _, m := range c.Modules {
		ids = append(ids, m.ID)
	}
	sort.Strings(ids)
	return ids
}

// parseModulePaths reads module_paths: each entry a directory, or {url, sha256}.
func (c *Config) parseModulePaths(n *yaml.Node) error {
	if n.Kind != yaml.SequenceNode {
		return &Error{"module_paths", n.Line, "want a list of directories or {url, sha256}"}
	}
	for i, e := range n.Content {
		at := fmt.Sprintf("module_paths[%d]", i)
		switch e.Kind {
		case yaml.ScalarNode:
			p := e.Value
			if !filepath.IsAbs(p) {
				p = filepath.Join(c.Dir, p)
			}
			c.ModulePaths = append(c.ModulePaths, filepath.Clean(p))
		case yaml.MappingNode:
			if err := checkKeys(e, at, ModuleURLKeys); err != nil {
				return err
			}
			var m struct{ URL, SHA256 string }
			for j := 0; j < len(e.Content); j += 2 {
				switch e.Content[j].Value {
				case "url":
					m.URL = e.Content[j+1].Value
				case "sha256":
					m.SHA256 = strings.ToLower(e.Content[j+1].Value)
				}
			}
			if !strings.HasPrefix(m.URL, "https://") || !strings.HasSuffix(m.URL, ".yaml") {
				return &Error{at + ".url", e.Line, "want an https address of a .yaml file"}
			}
			if m.SHA256 == "" {
				return &Error{at + ".sha256", e.Line, "required: a module file can add services and grants, so it must be pinned by digest"}
			}
			if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(m.SHA256) {
				return &Error{at + ".sha256", e.Line, "want a sha256 as 64 hex digits"}
			}
			c.ModuleURLs = append(c.ModuleURLs, ModuleURL{URL: m.URL, SHA256: m.SHA256, Line: e.Line})
		default:
			return &Error{at, e.Line, "want a directory or {url, sha256}"}
		}
	}
	return nil
}
