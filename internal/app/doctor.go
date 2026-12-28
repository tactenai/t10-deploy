package app

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
	"t10-deploy/internal/config"
	"t10-deploy/internal/plan"
)

// MinCompose is the oldest Docker Compose the rendered files need.
var MinCompose = [3]int{2, 24, 4}

// minFreeBytes is the room the images need, roughly.
const minFreeBytes = 10 << 30

// Probes are what doctor asks of the machine; tests replace them.
type Probes struct {
	Run       func(name string, args ...string) (string, error)
	Listen    func(addr string) error // nil when the address is free
	FreeBytes func(dir string) (uint64, bool)
}

func (p Probes) run(name string, args ...string) (string, error) {
	if p.Run != nil {
		return p.Run(name, args...)
	}
	out, err := exec.Command(name, args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func (p Probes) listen(addr string) error {
	if p.Listen != nil {
		return p.Listen(addr)
	}
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	return l.Close()
}

func (p Probes) free(dir string) (uint64, bool) {
	if p.FreeBytes != nil {
		return p.FreeBytes(dir)
	}
	return freeBytes(dir)
}

// Finding is one check's result.
type Finding struct {
	Check  string
	OK     bool
	Detail string // what was found
	Advice string // what to do, when it failed
}

// Doctor checks the machine and the config before up. It changes nothing: it
// renders into a temporary folder to learn the ports. It returns ExitError(1)
// when any check fails.
func Doctor(w io.Writer, o Options, pr Probes) error {
	var fs []Finding
	add := func(check string, ok bool, detail, advice string) {
		fs = append(fs, Finding{check, ok, detail, advice})
	}

	p, err := Load(o)
	if err != nil {
		advice := "fix the config; `t10-deploy plan` shows the same"
		if errors.Is(err, os.ErrNotExist) {
			advice = "there's no config yet: `t10-deploy init` writes one (or -f names another file)"
		}
		add("config", false, err.Error(), advice)
		return report(w, fs)
	}
	c := p.Config
	add("release", true, fmt.Sprintf("%s (%s)", p.Release.Name, p.Release.Source), "")
	if p.OK() {
		add("config", true, fmt.Sprintf("%d modules on", len(p.On)), "")
	} else {
		for _, e := range p.Errors {
			add("config", false, e, "fix it in "+filepath.Base(c.Path)+"; `t10-deploy plan` has the whole list")
		}
	}
	for _, key := range envRefs(c) {
		if _, ok := c.Env[key]; !ok {
			add("key "+key, false, "the config uses ${"+key+"}, which isn't set", "put "+key+"=... in .env beside the config, or in the environment")
		}
	}

	switch c.Target {
	case "compose":
		fs = append(fs, modelChecks(p)...)
		out, err := pr.run("docker", "version", "--format", "{{.Server.Version}}")
		if err != nil {
			add("docker", false, firstLine(out, err), "start Docker (Docker Desktop, or the docker service) and run this again")
		} else {
			add("docker", true, "server "+out, "")
		}
		ver, err := pr.run("docker", "compose", "version", "--short")
		switch {
		case err != nil:
			add("compose", false, firstLine(ver, err), "install Docker Compose v2 (the `docker compose` plugin)")
		case !atLeast(ver, MinCompose):
			add("compose", false, "version "+ver, fmt.Sprintf("update Docker Compose to %d.%d.%d or later", MinCompose[0], MinCompose[1], MinCompose[2]))
		default:
			add("compose", true, "version "+ver, "")
		}
		if p.OK() {
			for _, f := range portChecks(p, o, pr) {
				fs = append(fs, f)
			}
		}
	case "kubernetes":
		if out, err := pr.run("kubectl", "version", "--client"); err != nil {
			add("kubectl", false, firstLine(out, err), "install kubectl and point it at the cluster")
		} else {
			add("kubectl", true, firstLine(out, nil), "")
		}
		if out, err := pr.run("kubectl", "cluster-info"); err != nil {
			add("cluster", false, firstLine(out, err), "check `kubectl config current-context`; the cluster must be reachable")
		} else {
			add("cluster", true, "reachable", "")
		}
	}

	dir := c.Dir
	if n, ok := pr.free(dir); ok {
		if n < minFreeBytes {
			add("disk", false, fmt.Sprintf("%d GB free", n>>30), "the images need about 10 GB; free some space")
		} else {
			add("disk", true, fmt.Sprintf("%d GB free", n>>30), "")
		}
	}
	return report(w, fs)
}

func report(w io.Writer, fs []Finding) error {
	failed := 0
	for _, f := range fs {
		if f.OK {
			fmt.Fprintf(w, "  ok    %-14s %s\n", f.Check, f.Detail)
			continue
		}
		failed++
		fmt.Fprintf(w, "  FAIL  %-14s %s\n          -> %s\n", f.Check, f.Detail, f.Advice)
	}
	if failed > 0 {
		fmt.Fprintf(w, "\n%d problem(s).\n", failed)
		return ExitError(1)
	}
	fmt.Fprintln(w, "\nAll checks passed.")
	return nil
}

// modelChecks validates the effective core settings used by Compose. The
// gateway, when enabled, also uses these settings for its provider. Never put
// the resolved credentials (or a URL that might contain them) in a finding.
func modelChecks(p *plan.Plan) []Finding {
	var out []Finding
	if setting, ok := p.Setting("core", "model_api_key"); ok {
		value, missing := p.Config.Expand(setting)
		key := strings.TrimSpace(value)
		if len(missing) > 0 || key == "" || key == "your-provider-key" {
			out = append(out, Finding{"model_api_key", false, "model API key is empty or still the example placeholder",
				"set LLM_API_KEY (or the variable referenced by modules.core.model_api_key) in .env or the environment"})
		} else {
			out = append(out, Finding{"model_api_key", true, "configured (not verified with the provider)", ""})
		}
	}
	if setting, ok := p.Setting("core", "model_base_url"); ok {
		value, _ := p.Config.Expand(setting)
		if u, err := url.Parse(strings.TrimSpace(value)); err == nil {
			host := strings.TrimSuffix(u.Hostname(), ".")
			if strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback() {
				out = append(out, Finding{"model_base_url", false, "the model endpoint uses a container's loopback address",
					"use host.docker.internal instead for a model running on the host, or a reachable service name"})
			}
		}
	}
	return out
}

// portChecks renders into a temporary folder and tries every published port.
func portChecks(p *plan.Plan, o Options, pr Probes) []Finding {
	tmp, err := os.MkdirTemp("", "t10-doctor-")
	if err != nil {
		return nil
	}
	defer os.RemoveAll(tmp)
	ro := o
	ro.Out, ro.State, ro.File = filepath.Join(tmp, "out"), filepath.Join(tmp, "state"), ""
	if _, err := RenderPlan(io.Discard, p, ro); err != nil {
		return []Finding{{"ports", false, err.Error(), "`t10-deploy render` shows the same"}}
	}
	data, err := os.ReadFile(filepath.Join(ro.Out, "compose.yml"))
	if err != nil {
		return nil
	}
	var doc struct {
		Services map[string]struct {
			Ports []string `yaml:"ports"`
		} `yaml:"services"`
	}
	if yaml.Unmarshal(data, &doc) != nil {
		return nil
	}
	var out []Finding
	for _, svc := range SortedKeys(doc.Services) {
		for _, spec := range doc.Services[svc].Ports {
			bind, port, ok := hostPort(spec)
			if !ok {
				continue
			}
			if err := pr.listen(net.JoinHostPort(bind, port)); err != nil {
				out = append(out, Finding{"port " + port, false,
					fmt.Sprintf("%s wants %s:%s, which is in use", svc, bind, port),
					"stop what listens on it, or change expose.compose.port_offset in the config"})
			}
		}
	}
	if len(out) == 0 {
		out = append(out, Finding{"ports", true, "every published port is free", ""})
	}
	return out
}

// hostPort reads "127.0.0.1:28083:8083" or "28083:8083" into the host's side.
func hostPort(spec string) (bind, port string, ok bool) {
	spec = strings.TrimSuffix(strings.TrimSuffix(spec, "/tcp"), "/udp")
	parts := strings.Split(spec, ":")
	switch len(parts) {
	case 3:
		return parts[0], parts[1], true
	case 2:
		return "0.0.0.0", parts[0], true
	}
	return "", "", false
}

var envRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// envRefs is the ${NAME} (no default) the config file uses.
func envRefs(c *config.Config) []string {
	data, err := os.ReadFile(c.Path)
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		if i := strings.Index(line, "#"); i >= 0 {
			line = line[:i]
		}
		for _, m := range envRe.FindAllStringSubmatch(line, -1) {
			if !seen[m[1]] {
				seen[m[1]] = true
				out = append(out, m[1])
			}
		}
	}
	return out
}

func atLeast(ver string, min [3]int) bool {
	ver = strings.TrimPrefix(strings.TrimSpace(ver), "v")
	parts := strings.SplitN(ver, ".", 3)
	for i := 0; i < 3; i++ {
		n := 0
		if i < len(parts) {
			digits := parts[i]
			for j, r := range digits {
				if r < '0' || r > '9' {
					digits = digits[:j]
					break
				}
			}
			n, _ = strconv.Atoi(digits)
		}
		if n != min[i] {
			return n > min[i]
		}
	}
	return true
}

func firstLine(out string, err error) string {
	if out != "" {
		return strings.SplitN(out, "\n", 2)[0]
	}
	if err != nil {
		return err.Error()
	}
	return ""
}
