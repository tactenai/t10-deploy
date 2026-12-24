// Package wire resolves the references in module files for one target, and
// builds the settings several services share from the modules that are on.
// Nothing here knows a module by name: every list is added up from what module
// files provide.
package wire

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"t10-deploy/internal/catalog"
	"t10-deploy/internal/config"
	"t10-deploy/internal/plan"
	"t10-deploy/internal/secrets"
)

// Value is a resolved setting.
type Value struct {
	Text   string
	Secret bool   // holds a secret: kept out of the output in production and on Kubernetes
	Absent bool   // names something that isn't deployed: the setting is left out
	Ref    string // the secret, when the value is exactly one {secret:...}
}

// Wire resolves references for one plan and target.
type Wire struct {
	P        *plan.Plan
	Target   string
	Store    *secrets.Store
	FilesRel string            // how rendered files are named from the output, such as ./config/light
	StateDir string            // where production secrets and files live
	Files    map[string]bool   // rendered files something refers to
	services map[string]svcRef // every service that runs
	order    []string
	secrets  map[string]catalog.SecretSpec
	Used     map[string]bool // secrets something refers to
}

type svcRef struct {
	mod *catalog.Module
	svc *catalog.Service
}

// New prepares a Wire for a checked plan.
func New(p *plan.Plan, store *secrets.Store, filesRel string) *Wire {
	w := &Wire{P: p, Target: p.Config.Target, Store: store, FilesRel: filesRel, Files: map[string]bool{},
		services: map[string]svcRef{}, secrets: map[string]catalog.SecretSpec{}, Used: map[string]bool{}}
	for _, m := range p.Modules() {
		for name, spec := range m.Secrets {
			w.secrets[name] = spec
		}
		for _, s := range m.ServiceList() {
			if !w.runs(s.Service) || !w.settingsMatch(m, s.When) {
				continue
			}
			w.services[s.Name] = svcRef{m, s.Service}
			w.order = append(w.order, s.Name)
		}
	}
	return w
}

func (w *Wire) runs(s *catalog.Service) bool {
	if w.Target == "kubernetes" && s.Kube.Skip {
		return false
	}
	switch s.Infra {
	case "postgres":
		return w.P.Config.Infra.Postgres.Internal
	case "livekit":
		return w.P.Config.Infra.LiveKit.Internal
	}
	return true
}

// Services returns the services that run, in module and file order.
func (w *Wire) Services() []string { return w.order }

// Has says whether a service runs.
func (w *Wire) Has(name string) bool { _, ok := w.services[name]; return ok }

// Module returns the module that runs a service.
func (w *Wire) Module(name string) *catalog.Module { return w.services[name].mod }

// Service returns a running service.
func (w *Wire) Service(name string) *catalog.Service { return w.services[name].svc }

var refRe = regexp.MustCompile(`\{(url|public|issuer|host|hostport|ws|ws_public|bind|dev|name|ns|secret|sha256|db|image|setting|list|mcp|mcp_server|tools|modules_mcp|router|file|mode|state|domain)(?::([A-Za-z0-9_.:/@+-]+))?\}`)

// Resolve replaces every reference in s. A reference to something that isn't
// deployed makes the whole value Absent.
func (w *Wire) Resolve(m *catalog.Module, s string) (Value, error) {
	var out Value
	var firstErr error
	text := refRe.ReplaceAllStringFunc(s, func(ref string) string {
		sm := refRe.FindStringSubmatch(ref)
		v, err := w.ref(m, sm[1], sm[2])
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("%s: %s: %w", m.File, ref, err)
			}
			return ""
		}
		out.Secret = out.Secret || v.Secret
		out.Absent = out.Absent || v.Absent
		return v.Text
	})
	out.Text = text
	if m := refRe.FindStringSubmatch(s); m != nil && m[0] == s && m[1] == "secret" {
		out.Ref = m[2]
	}
	if w.Target == "kubernetes" && strings.Contains(text, "${") {
		// Kubernetes has no step that fills ${NAME} in from .env: do it here.
		out.Text, _ = w.P.Config.Expand(text)
	}
	return out, firstErr
}

func (w *Wire) ref(m *catalog.Module, kind, arg string) (Value, error) {
	c := w.P.Config
	switch kind {
	case "bind":
		return Value{Text: c.Expose.Bind}, nil
	case "dev":
		return Value{Text: strconv.FormatBool(c.Mode == "local")}, nil
	case "mode":
		return Value{Text: c.Mode}, nil
	case "name":
		return Value{Text: c.Name}, nil
	case "domain":
		return Value{Text: c.Expose.Domain}, nil
	case "state":
		if w.StateDir == "" {
			return Value{}, fmt.Errorf("{state} needs a state directory")
		}
		return Value{Text: w.StateDir}, nil
	case "ns":
		return Value{Text: c.Namespace}, nil
	case "url", "ws":
		u, ok, err := w.url(arg)
		if err != nil || !ok {
			return Value{Absent: !ok}, err
		}
		if kind == "ws" {
			u = toWS(u)
		}
		return Value{Text: u}, nil
	case "public", "ws_public", "issuer":
		u, ok, err := w.public(arg, kind == "issuer")
		if err != nil || !ok {
			return Value{Absent: !ok}, err
		}
		if kind == "ws_public" {
			u = toWS(u)
		}
		return Value{Text: u}, nil
	case "host":
		ref, ok := w.services[arg]
		if !ok {
			return Value{Absent: true}, nil
		}
		return Value{Text: publicHost(arg, ref.svc) + "." + c.Expose.Domain}, nil
	case "hostport":
		ref, ok := w.services[arg]
		if !ok {
			return Value{Absent: true}, nil
		}
		return Value{Text: strconv.Itoa(w.hostPort(ref.svc))}, nil
	case "secret", "sha256":
		v, err := w.secret(arg)
		if err != nil {
			return Value{}, err
		}
		if kind == "sha256" {
			sum := sha256.Sum256([]byte(v))
			return Value{Text: hex.EncodeToString(sum[:])}, nil
		}
		return Value{Text: v, Secret: !w.secrets[arg].Public}, nil
	case "db":
		return w.db(arg)
	case "image":
		ref, ok := w.Image(arg)
		if !ok {
			return Value{}, fmt.Errorf("release %s has no %s", w.P.Release.Name, arg)
		}
		return Value{Text: ref}, nil
	case "setting":
		return w.setting(m, arg)
	case "list":
		name, sub, _ := strings.Cut(arg, ":")
		return w.list(name, sub)
	case "mcp", "mcp_server":
		return w.mcp(kind, arg)
	case "tools":
		if t := w.provided(func(p catalog.Provides) *catalog.Endpoint { return p.Tools }); t != nil {
			u, _, err := w.url(t.Service)
			return Value{Text: u}, err
		}
		return Value{}, nil
	case "modules_mcp":
		t := w.provided(func(p catalog.Provides) *catalog.Endpoint { return p.Tools })
		if t == nil || len(w.moduleServers()) == 0 {
			return Value{}, nil
		}
		u, _, err := w.url(t.Service)
		return Value{Text: u + "/mcp/modules"}, err
	case "router":
		return w.router()
	case "file":
		w.Files[arg] = true
		return Value{Text: w.FilesRel + "/" + arg}, nil
	}
	return Value{}, fmt.Errorf("unknown reference")
}

func toWS(u string) string {
	if r, ok := strings.CutPrefix(u, "https://"); ok {
		return "wss://" + r
	}
	if r, ok := strings.CutPrefix(u, "http://"); ok {
		return "ws://" + r
	}
	return u
}

// url is a service's address inside the deployment. A service that runs on
// external infra answers with that infra's URL.
func (w *Wire) url(name string) (string, bool, error) {
	ref, ok := w.services[name]
	if !ok {
		if s := w.infraURL(name); s != "" {
			return s, true, nil
		}
		return "", false, nil
	}
	if w.Target == "kubernetes" {
		return fmt.Sprintf("http://%s.%s.svc.cluster.local:%d", ref.svc.Kube.Name, w.P.Config.Namespace, ref.svc.KubePort), true, nil
	}
	return fmt.Sprintf("http://%s:%d", name, ref.svc.Port), true, nil
}

// infraURL is the URL infra given from outside answers for a service that would
// otherwise run it.
func (w *Wire) infraURL(name string) string {
	owner := w.P.Catalog.ServiceOwner(name)
	if owner == nil || !w.P.IsOn(owner.ID) {
		return ""
	}
	if owner.Service(name).Infra == "livekit" {
		return w.P.Config.Infra.LiveKit.URL
	}
	return ""
}

func publicHost(name string, s *catalog.Service) string {
	if s.PublicHost != "" {
		return s.PublicHost
	}
	return name
}

func (w *Wire) hostPort(s *catalog.Service) int {
	if s.NoOffset {
		return s.HostPort
	}
	return s.HostPort + w.P.Config.Expose.PortOffset
}

// public is a service's address as a browser or another machine reaches it.
func (w *Wire) public(name string, issuer bool) (string, bool, error) {
	c := w.P.Config
	if u, ok := c.Expose.Public[name]; ok {
		return strings.TrimRight(u, "/"), true, nil
	}
	ref, ok := w.services[name]
	if !ok {
		if s := w.infraURL(name); s != "" {
			return s, true, nil
		}
		return "", false, nil
	}
	if c.Expose.Domain != "" {
		return "https://" + publicHost(name, ref.svc) + "." + c.Expose.Domain, true, nil
	}
	if c.Mode == "production" {
		return "", false, fmt.Errorf("%s has no public address: give expose.domain or expose.public.%s", name, name)
	}
	host := "127.0.0.1"
	if issuer {
		host = "localhost" // the issuer every token names, as the services check it
	}
	port := ref.svc.KubePort
	if w.Target == "compose" {
		port = w.hostPort(ref.svc)
	}
	return fmt.Sprintf("http://%s:%d", host, port), true, nil
}

func (w *Wire) secret(name string) (string, error) {
	spec, ok := w.secrets[name]
	if !ok {
		return "", fmt.Errorf("no module that is on declares secret %s", name)
	}
	w.Used[name] = true
	return w.Store.Get(name, secrets.Spec{Shape: spec.Shape, Dev: spec.Dev, Size: spec.Size})
}

// db is a service's database URL.
func (w *Wire) db(name string) (Value, error) {
	pg := w.P.Config.Infra.Postgres
	if pg.URL != "" {
		u := strings.ReplaceAll(pg.URL, "{db}", name)
		return w.expandUser(u, true), nil
	}
	if pg.Secret != "" {
		// Read from the existing Secret by key: the kubernetes renderer maps it.
		return Value{Text: "secret:" + pg.Secret + "/" + name, Secret: true}, nil
	}
	pass, err := w.secret("postgres_password")
	if err != nil {
		return Value{}, err
	}
	host := "postgres:5432"
	if w.Target == "kubernetes" {
		host = fmt.Sprintf("postgres.%s.svc.cluster.local:5432", w.P.Config.Namespace)
	}
	return Value{Text: fmt.Sprintf("postgres://t10:%s@%s/%s?sslmode=disable", pass, host, name), Secret: true}, nil
}

// expandUser keeps ${NAME} for Compose to fill in from .env, and fills it in
// itself for Kubernetes, which has no such step.
func (w *Wire) expandUser(v string, secret bool) Value {
	if w.Target == "compose" || !strings.Contains(v, "${") {
		return Value{Text: v}
	}
	out, _ := w.P.Config.Expand(v)
	return Value{Text: out, Secret: secret}
}

func (w *Wire) setting(m *catalog.Module, arg string) (Value, error) {
	id, name := m.ID, arg
	if a, b, ok := strings.Cut(arg, "."); ok {
		id, name = a, b
	}
	mod, ok := w.P.Catalog.Modules[id]
	if !ok {
		return Value{}, fmt.Errorf("no module %s", id)
	}
	s, ok := mod.Setting(name)
	if !ok {
		return Value{}, fmt.Errorf("%s has no setting %s", id, name)
	}
	if !w.P.IsOn(id) || !s.AppliesTo(w.Target) {
		return Value{Absent: true}, nil
	}
	v, ok := w.P.Settings[id][name]
	if !ok {
		return Value{}, nil
	}
	if s.Type == "json" {
		if _, isText := v.(string); !isText {
			// A list or map in t10.yaml goes to the service as compact JSON. On
			// Compose a $ in it, such as a check's regular expression, is
			// escaped, so Compose doesn't take it for a variable.
			b, err := json.Marshal(v)
			if err != nil {
				return Value{}, fmt.Errorf("%s.%s: %w", id, name, err)
			}
			text := string(b)
			if w.Target == "compose" {
				text = strings.ReplaceAll(text, "$", "$$")
			}
			return Value{Text: text}, nil
		}
	}
	text := fmt.Sprint(v)
	if l, ok := v.([]any); ok {
		parts := make([]string, len(l))
		for i, x := range l {
			parts[i] = fmt.Sprint(x)
		}
		text = strings.Join(parts, ",")
	}
	return w.expandUser(text, s.Type == "secret"), nil
}

func (w *Wire) provided(get func(catalog.Provides) *catalog.Endpoint) *catalog.Endpoint {
	for _, m := range w.P.Modules() {
		if e := get(m.Provides); e != nil {
			return e
		}
	}
	return nil
}

// Harnesses returns the harnesses that are on, in module order.
func (w *Wire) Harnesses() []*catalog.Harness {
	var out []*catalog.Harness
	for _, m := range w.P.Modules() {
		if h := m.Provides.Harness; h != nil && w.Has(h.Service) {
			out = append(out, h)
		}
	}
	return out
}

func (w *Wire) servers() []catalog.MCP {
	var out []catalog.MCP
	for _, m := range w.P.Modules() {
		for _, s := range m.Provides.MCP {
			if w.Has(s.Service) {
				out = append(out, s)
			}
		}
	}
	return out
}

func (w *Wire) server(name string) (catalog.MCP, bool) {
	for _, s := range w.servers() {
		if s.Server == name {
			return s, true
		}
	}
	return catalog.MCP{}, false
}

func (w *Wire) moduleServers() []string {
	var out []string
	for _, s := range w.servers() {
		if s.Module {
			out = append(out, s.Server)
		}
	}
	return out
}

func (w *Wire) mcp(kind, name string) (Value, error) {
	s, ok := w.server(name)
	if !ok {
		return Value{Absent: true}, nil
	}
	tools := w.provided(func(p catalog.Provides) *catalog.Endpoint { return p.Tools })
	if tools != nil && s.ViaTools != "" {
		if kind == "mcp_server" {
			if s.ViaTools == "modules" {
				return Value{Text: "modules"}, nil
			}
			return Value{Text: s.Server}, nil
		}
		if s.ViaTools == "modules" {
			return Value{}, nil // reached through /mcp/modules
		}
		u, _, err := w.url(tools.Service)
		return Value{Text: u + "/mcp/" + s.Server}, err
	}
	if kind == "mcp_server" {
		return Value{Text: s.Server}, nil
	}
	u, _, err := w.url(s.Service)
	return Value{Text: u + s.Path}, err
}

func (w *Wire) router() (Value, error) {
	if r := w.provided(func(p catalog.Provides) *catalog.Endpoint { return p.Router }); r != nil && w.Has(r.Service) {
		u, _, err := w.url(r.Service)
		return Value{Text: u}, err
	}
	for _, h := range w.Harnesses() {
		if h.Default {
			u, _, err := w.url(h.Service)
			return Value{Text: u}, err
		}
	}
	return Value{}, fmt.Errorf("no router and no default harness")
}

func (w *Wire) list(name, sub string) (Value, error) {
	var parts []string
	switch name {
	case "modules": // workbench's MODULE_URLS
		for _, m := range w.P.Modules() {
			if wb := m.Provides.Workbench; wb != nil && w.Has(wb.Service) {
				u, _, err := w.url(wb.Service)
				if err != nil {
					return Value{}, err
				}
				parts = append(parts, wb.ID+"="+u)
			}
		}
	case "agents", "agents_routed": // workbench's AGENT_URLS: each agent to its harness, or all to the router
		router, err := w.router()
		if err != nil {
			return Value{}, err
		}
		for _, h := range w.Harnesses() {
			u, _, err := w.url(h.Service)
			if err != nil {
				return Value{}, err
			}
			if name == "agents_routed" {
				u = router.Text
			} else {
				u += h.Path
			}
			parts = append(parts, h.Agent+"="+u)
		}
	case "replicas": // the routers' replica tables: <agent>.<instance>=harness
		for _, h := range w.Harnesses() {
			for _, r := range w.Replicas(h) {
				parts = append(parts, h.Agent+"."+r[0]+"="+r[1])
			}
		}
	case "grant_actions", "grant_audiences":
		h := w.harness(sub)
		if h == nil {
			return Value{}, fmt.Errorf("no harness %s is on", sub)
		}
		actions, audiences := w.Grant(h)
		parts = actions
		if name == "grant_audiences" {
			parts = audiences
		}
	case "tool_servers": // ai-gateway-tools' TOOL_SERVERS: server=audience@url
		for _, s := range w.servers() {
			if s.ViaTools == "" {
				continue
			}
			u, _, err := w.url(s.Service)
			if err != nil {
				return Value{}, err
			}
			parts = append(parts, s.Server+"="+s.Audience+"@"+u+s.Path)
		}
	case "tool_module_servers":
		parts = w.moduleServers()
	case "runtime_audiences": // a clients.yaml runtime's audiences, as ClientsYAML writes them
		_, aud, err := w.RuntimeGrant(sub)
		if err != nil {
			return Value{}, err
		}
		parts = aud
	default:
		contributed, err := w.contributed(name)
		if err != nil {
			return Value{}, err
		}
		if len(contributed) == 0 {
			// Nobody on the list: the setting is left out, as the service's
			// own empty default.
			return Value{Absent: true}, nil
		}
		parts = contributed
	}
	return Value{Text: strings.Join(parts, ",")}, nil
}

// contributed is the union of the lists modules add to by provides.lists, from
// the modules that are on, in module order. name may join several with +, such
// as audit_readers+audit_content_readers. A name no module in the catalog adds
// to is an error, so a typo isn't an empty list.
func (w *Wire) contributed(name string) ([]string, error) {
	var parts []string
	for _, one := range strings.Split(name, "+") {
		known := false
		for _, m := range w.P.Catalog.Modules {
			if _, ok := m.Provides.Lists[one]; ok {
				known = true
				break
			}
		}
		if !known {
			return nil, fmt.Errorf("unknown list %s", one)
		}
		for _, m := range w.P.Modules() {
			for _, entry := range m.Provides.Lists[one] {
				v, err := w.Resolve(m, entry)
				if err != nil {
					return nil, err
				}
				if !v.Absent {
					parts = appendNew(parts, v.Text)
				}
			}
		}
	}
	return parts, nil
}

// Replicas lists a harness's replicas as [instance, URL]: on Compose its one
// instance; on a cluster each StatefulSet pod by name, at its own address.
func (w *Wire) Replicas(h *catalog.Harness) [][2]string {
	ref := w.services[h.Service]
	if w.Target == "kubernetes" {
		pods := h.Pods
		if pods == 0 {
			pods = 1
		}
		var out [][2]string
		for i := 0; i < pods; i++ {
			pod := fmt.Sprintf("%s-%d", ref.svc.Kube.Name, i)
			out = append(out, [2]string{pod, fmt.Sprintf("http://%s.%s.%s.svc.cluster.local:%d%s", pod, ref.svc.Kube.Name, w.P.Config.Namespace, ref.svc.KubePort, h.Path)})
		}
		return out
	}
	u, _, _ := w.url(h.Service)
	return [][2]string{{h.Instance, u + h.Path}}
}

func (w *Wire) harness(service string) *catalog.Harness {
	for _, h := range w.Harnesses() {
		if h.Service == service {
			return h
		}
	}
	return nil
}

// Grant is what a harness's runs may do and reach: its own actions and those
// of each MCP server it uses that is on; its own audience, those servers', and
// the tool and model gateways' when they're on. Its grant settings and its
// clients.yaml runtime both come from here.
func (w *Wire) Grant(h *catalog.Harness) (actions, audiences []string) {
	actions = append(actions, h.Actions...)
	audiences = append(audiences, h.Audience)
	for _, name := range h.Uses {
		if s, ok := w.server(name); ok {
			actions = appendNew(actions, s.Actions...)
			audiences = appendNew(audiences, s.Audience)
		}
	}
	if t := w.provided(func(p catalog.Provides) *catalog.Endpoint { return p.Tools }); t != nil {
		audiences = appendNew(audiences, t.Audience)
	}
	if m := w.provided(func(p catalog.Provides) *catalog.Endpoint { return p.Model }); m != nil {
		audiences = appendNew(audiences, m.Audience)
	}
	return actions, audiences
}

func appendNew(list []string, items ...string) []string {
	for _, it := range items {
		found := false
		for _, l := range list {
			if l == it {
				found = true
				break
			}
		}
		if !found {
			list = append(list, it)
		}
	}
	return list
}

// EnvVar is one resolved environment entry, with the key node it came from so
// its comment carries into the output.
type EnvVar struct {
	Key   *yaml.Node
	Value Value
}

// Env merges and resolves a service's environment: its own, its mode's, then
// every link whose modules are all on, in module order. A later entry replaces
// an earlier one in place.
func (w *Wire) Env(name string) ([]EnvVar, error) {
	ref, ok := w.services[name]
	if !ok {
		return nil, fmt.Errorf("service %s doesn't run", name)
	}
	var out []EnvVar
	index := map[string]int{}
	add := func(m *catalog.Module, node *yaml.Node) error {
		if node == nil || node.Kind == 0 {
			return nil
		}
		if node.Kind != yaml.MappingNode {
			return fmt.Errorf("%s: env of %s: want a map", m.File, name)
		}
		for i := 0; i < len(node.Content); i += 2 {
			k, v := node.Content[i], node.Content[i+1]
			val, err := w.Resolve(m, v.Value)
			if err != nil {
				return err
			}
			if j, ok := index[k.Value]; ok {
				out[j].Value = val
				if k.HeadComment != "" {
					out[j].Key = k
				}
				continue
			}
			index[k.Value] = len(out)
			out = append(out, EnvVar{k, val})
		}
		return nil
	}
	if err := add(ref.mod, &ref.svc.Env); err != nil {
		return nil, err
	}
	if n := modeEnv(&ref.svc.EnvByMode, w.P.Config.Mode); n != nil {
		if err := add(ref.mod, n); err != nil {
			return nil, err
		}
	}
	if n := modeEnv(&ref.svc.EnvByTarget, w.Target); n != nil {
		if err := add(ref.mod, n); err != nil {
			return nil, err
		}
	}
	for _, m := range w.P.Modules() {
		for _, l := range m.Links {
			if !w.LinkOn(m, l) {
				continue
			}
			if n, ok := l.Env[name]; ok {
				if err := add(m, &n); err != nil {
					return nil, err
				}
			}
		}
	}
	kept := out[:0]
	for _, e := range out {
		if !e.Value.Absent {
			kept = append(kept, e)
		}
	}
	return kept, nil
}

func modeEnv(n *yaml.Node, mode string) *yaml.Node {
	if n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i < len(n.Content); i += 2 {
		if n.Content[i].Value == mode {
			return n.Content[i+1]
		}
	}
	return nil
}

func (w *Wire) settingsMatch(m *catalog.Module, when map[string]string) bool {
	for k, want := range when {
		if fmt.Sprint(w.P.Settings[m.ID][k]) != want {
			return false
		}
	}
	return true
}

// LinkOn says whether a link applies: every module it names is on, and the
// settings it names have its values.
func (w *Wire) LinkOn(m *catalog.Module, l catalog.Link) bool {
	for _, id := range l.With {
		if !w.P.IsOn(id) {
			return false
		}
	}
	for k, want := range l.When {
		if fmt.Sprint(w.P.Settings[m.ID][k]) != want {
			return false
		}
	}
	return true
}

// Databases lists every database a module that is on asks for, in module order.
func (w *Wire) Databases() []string {
	var out []string
	for _, m := range w.P.Modules() {
		out = append(out, m.Database...)
	}
	return out
}

// Accounts lists auth setup's service-account secrets for the modules that are on.
func (w *Wire) Accounts() ([]EnvVar, error) {
	var out []EnvVar
	for _, m := range w.P.Modules() {
		for _, a := range m.Accounts {
			v, err := w.Resolve(m, "{secret:"+a.Secret+"}")
			if err != nil {
				return nil, err
			}
			out = append(out, EnvVar{&yaml.Node{Kind: yaml.ScalarNode, Value: a.SeedEnv}, v})
		}
	}
	return out, nil
}

// Names every service a value names by its in-deployment address, for the
// no-dangling-names check.
var hostRe = regexp.MustCompile(`https?://([a-z0-9-]+)(?:\.[a-z0-9-]+\.svc\.cluster\.local)?:\d+`)

// HostsIn lists the service names a value addresses.
func HostsIn(v string) []string {
	var out []string
	for _, m := range hostRe.FindAllStringSubmatch(v, -1) {
		if m[1] != "localhost" { // a public address, reached from outside
			out = append(out, m[1])
		}
	}
	sort.Strings(out)
	return out
}

// ImageRef is the image a service runs: the release's pin, or the module
// setting image_from names.
func (w *Wire) ImageRef(name string) string {
	ref, ok := w.services[name]
	if !ok {
		return ""
	}
	if ref.svc.ImageFrom != "" {
		v, _ := w.P.Setting(ref.mod.ID, ref.svc.ImageFrom)
		return v
	}
	if ref.svc.Image == "" {
		return ""
	}
	pin, _ := w.Image(ref.svc.Image)
	return pin
}

// Image is an image's reference: the config's override, or the release's pin.
func (w *Wire) Image(name string) (string, bool) {
	if ref, ok := w.P.Config.Images[name]; ok {
		return ref, true
	}
	ref, ok := w.P.Release.Image(name)
	if ok && w.P.Config.LocalBuilds {
		if i := strings.LastIndex(ref, ":sha-"); i >= 0 {
			return name + ":" + ref[i+len(":sha-"):], true
		}
	}
	return ref, ok
}

// SecretSpec returns the spec of a secret a module that is on declares.
func (w *Wire) SecretSpec(name string) (catalog.SecretSpec, bool) {
	s, ok := w.secrets[name]
	return s, ok
}

// Config returns the plan's config.
func (w *Wire) Config() *config.Config { return w.P.Config }
