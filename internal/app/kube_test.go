package app

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	t10deploy "t10-deploy"
	"t10-deploy/internal/catalog"
)

// fixtures writes, for every module's Kubernetes paths, a kustomization with a
// workload and a Service for each of the module's services, as the component
// repos' deploy/k8s directories have.
func fixtures(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	cat, err := catalog.Load(t10deploy.Modules())
	if err != nil {
		t.Fatal(err)
	}
	write := func(p, data string) {
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Each module's workloads go in its first resource; a module with none of its
	// own (tools, inside ai-gateway's manifests) puts them in a needed module's.
	extra := map[string][]string{}
	for _, id := range cat.IDs() {
		m := cat.Modules[id]
		if len(m.Kubernetes.Resources) > 0 {
			continue
		}
		for _, need := range m.Needs() {
			if r := cat.Modules[need].Kubernetes.Resources; len(r) > 0 {
				for _, s := range m.ServiceList() {
					if !s.Kube.Skip && s.Infra == "" {
						extra[r[0]] = append(extra[r[0]], workload(s.Service, s.Name))
					}
				}
				break
			}
		}
	}
	for _, id := range cat.IDs() {
		m := cat.Modules[id]
		var main []string
		for _, s := range m.ServiceList() {
			if s.Kube.Skip || s.Infra != "" {
				continue
			}
			main = append(main, s.Name)
		}
		for i, p := range m.Kubernetes.Resources {
			var docs []string
			if i == 0 {
				for _, name := range main {
					docs = append(docs, workload(m.Service(name), name))
				}
				docs = append(docs, extra[p]...)
			}
			if len(docs) == 0 {
				docs = append(docs, fmt.Sprintf("apiVersion: v1\nkind: ConfigMap\nmetadata: {name: %s-extra}\n", filepath.Base(p)))
			}
			write(filepath.Join(root, p, "manifests.yaml"), strings.Join(docs, "---\n"))
			write(filepath.Join(root, p, "kustomization.yaml"), "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources: [manifests.yaml]\n")
		}
		for _, p := range m.Kubernetes.Components {
			name := "fixture-" + strings.NewReplacer("/", "-", ".", "-").Replace(p)
			write(filepath.Join(root, p, "kustomization.yaml"), "apiVersion: kustomize.config.k8s.io/v1alpha1\nkind: Component\nconfigMapGenerator:\n  - {name: "+name+", literals: [a=b]}\n")
		}
		for infra, p := range m.Kubernetes.Infra {
			var docs []string
			for _, s := range m.ServiceList() {
				if s.Infra == infra {
					docs = append(docs, workload(s.Service, s.Name))
				}
			}
			write(filepath.Join(root, p, "manifests.yaml"), strings.Join(docs, "---\n"))
			write(filepath.Join(root, p, "kustomization.yaml"), "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources: [manifests.yaml]\n")
		}
	}
	return root
}

func workload(s *catalog.Service, name string) string {
	port := s.KubePort
	if port == 0 {
		port = 8080
	}
	image := s.Image
	if image == "" {
		image = name
	}
	return fmt.Sprintf(`apiVersion: apps/v1
kind: %s
metadata: {name: %s, namespace: t10}
spec:
  selector: {matchLabels: {app: %s}}
  template:
    metadata: {labels: {app: %s}}
    spec:
      containers:
        - name: %s
          image: %s:latest
          env:
            - {name: FROM_COMPONENT, value: kept}
---
apiVersion: v1
kind: Service
metadata: {name: %s, namespace: t10}
spec:
  type: ClusterIP
  selector: {app: %s}
  ports: [{port: %d}]
`, s.Kube.Kind, s.Kube.Name, name, name, s.Kube.Container, image, s.Kube.Name, name, port)
}

func kubectl(t *testing.T) {
	t.Helper()
	if err := exec.Command("kubectl", "version", "--client").Run(); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("CI needs kubectl for this test")
		}
		t.Skip("no kubectl here")
	}
}

func build(t *testing.T, dir string) string {
	t.Helper()
	out, err := exec.Command("kubectl", "kustomize", "--load-restrictor", "LoadRestrictionsNone", dir).CombinedOutput()
	if err != nil {
		t.Fatalf("kustomize build %s: %v\n%s", dir, err, out)
	}
	return string(out)
}

func renderKube(t *testing.T, root, y string) (out, state, built string) {
	t.Helper()
	y = "target: kubernetes\nexpose:\n  kubernetes: {components: " + root + "}\n" + y
	p := mkPlan(t, y)
	ok(t, p)
	out, state = t.TempDir(), t.TempDir()
	var buf bytes.Buffer
	if _, err := RenderPlan(&buf, p, Options{Out: out, State: state}); err != nil {
		t.Fatal(err)
	}
	return out, state, build(t, out)
}

func TestKubeEveryModuleBuilds(t *testing.T) {
	kubectl(t)
	root := fixtures(t)
	cat, _ := catalog.Load(t10deploy.Modules())
	all := ""
	for _, id := range cat.IDs() {
		y := "modules:\n  " + id + ": on\n"
		all += "  " + id + ": on\n"
		renderKube(t, root, y)
	}
	_, _, built := renderKube(t, root, "modules:\n"+all)
	for _, want := range []string{"kind: StatefulSet\nmetadata:\n  name: agent-ti", "name: t10-console", "image: ghcr.io/xiant10/workbench:sha-733b3d5"} {
		if !strings.Contains(built, want) {
			t.Errorf("built output lacks %q", want)
		}
	}
}

func TestKubeOnlyModulesThatAreOn(t *testing.T) {
	kubectl(t)
	root := fixtures(t)
	_, _, built := renderKube(t, root, "modules:\n  ti: on\n")
	if strings.Contains(built, "t10-knowledge") {
		t.Fatal("knowledge is off but in the manifests")
	}
	if !strings.Contains(built, "name: FROM_COMPONENT") {
		t.Fatal("the component's own env was lost")
	}
}

func TestKubeAddresses(t *testing.T) {
	kubectl(t)
	root := fixtures(t)
	_, _, built := renderKube(t, root, "namespace: t10\nmodules:\n  ti: on\n  knowledge: on\n")
	if !strings.Contains(built, "value: http://t10-knowledge.t10.svc.cluster.local:18050/mcp") {
		t.Fatalf("knowledge URL:\n%s", built)
	}
}

func TestKubeSecretsStayOut(t *testing.T) {
	kubectl(t)
	root := fixtures(t)
	out, state, built := renderKube(t, root, "mode: production\nexpose:\n  domain: example.com\nmodules:\n  console: on\n")
	data, _ := os.ReadFile(filepath.Join(state, "secrets.json"))
	var overlay strings.Builder
	filepath.Walk(out, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			b, _ := os.ReadFile(p)
			overlay.Write(b)
		}
		return nil
	})
	for _, line := range strings.Split(string(data), "\n") {
		_, v, ok := strings.Cut(line, `": "`)
		v = strings.TrimSuffix(strings.TrimSpace(v), `",`)
		v = strings.TrimSuffix(v, `"`)
		if ok && len(v) >= 8 && !strings.Contains(v, `\n`) && strings.Contains(overlay.String(), v) {
			t.Errorf("a secret is in the overlay: %.8s…", v)
		}
	}
	if !regexp.MustCompile(`secretKeyRef:\s+key: AUTH_CLIENT_SECRET\s+name: t10-wired-t10-console`).MatchString(built) {
		t.Fatalf("console's secret by reference:\n%s", built)
	}
	if !strings.Contains(built, "kind: Ingress") || !strings.Contains(built, "host: t10-console.example.com") {
		t.Fatal("ingress hosts for the domain")
	}
}

func TestKubeExistingSecretForPostgres(t *testing.T) {
	kubectl(t)
	root := fixtures(t)
	_, _, built := renderKube(t, root, "infra:\n  postgres: {secret: t10-postgres}\n")
	if !regexp.MustCompile(`key: collab\s+name: t10-postgres`).MatchString(built) {
		t.Fatalf("collab's database from the existing Secret:\n%s", built)
	}
	if strings.Contains(built, "name: postgres\n") {
		t.Fatal("an in-cluster Postgres with an existing Secret")
	}
}

func TestKubeLoadBalancer(t *testing.T) {
	kubectl(t)
	root := fixtures(t)
	_, _, built := renderKube(t, root, "modules:\n  console: on\n")
	for _, svc := range []string{"auth-server", "workbench", "t10-console"} {
		if !strings.Contains(built, "name: "+svc+"\n  namespace: t10\nspec:\n  ports:\n  - port: ") || !strings.Contains(built, "type: LoadBalancer") {
			t.Errorf("%s isn't a LoadBalancer", svc)
		}
	}
	if strings.Contains(built, "kind: Ingress") {
		t.Fatal("an Ingress on one machine")
	}
}

// On a cluster the classes' JSON goes as it is, with no Compose escaping, and
// control's secrets key comes from a Secret (add-runtime-environments 7.1).
func TestKubeEnvironments(t *testing.T) {
	kubectl(t)
	root := fixtures(t)
	_, _, built := renderKube(t, root, "modules:\n  sandbox:\n    environment_hosts: host1\n    environment_classes: [{name: m, system: macos, checks: [{command: sw_vers, match: \"15$\"}]}]\n  external-agents: on\n")
	if !strings.Contains(built, `value: '[{"checks":[{"command":"sw_vers","match":"15$"}],"name":"m","system":"macos"}]'`) {
		t.Fatalf("SANDBOX_ENV_CLASSES:\n%s", built)
	}
	if !strings.Contains(built, "name: AGENT_SECRETS_KEY\n          valueFrom:") {
		t.Fatalf("AGENT_SECRETS_KEY isn't from a Secret:\n%s", built)
	}
}
