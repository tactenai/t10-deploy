package app

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"testing/fstest"

	"gopkg.in/yaml.v3"

	t10deploy "t10-deploy"
	"t10-deploy/internal/catalog"
	"t10-deploy/internal/compose"
	"t10-deploy/internal/config"
	"t10-deploy/internal/plan"
	"t10-deploy/internal/release"
	"t10-deploy/internal/secrets"
	"t10-deploy/internal/wire"
)

const release0 = "v2026.12.11.4"

// testEnv is what a person's .env would hold for the configs here.
var testEnv = map[string]string{"LLM_BASE_URL": "https://provider.example/v1", "LLM_API_KEY": "sk-test-key-value"}

func mkPlan(t *testing.T, y string) *plan.Plan {
	t.Helper()
	return mkPlanEnv(t, y, testEnv)
}

func mkPlanEnv(t *testing.T, y string, env map[string]string) *plan.Plan {
	t.Helper()
	dir := t.TempDir()
	if !strings.Contains(y, "release:") {
		y = "release: " + release0 + "\n" + y
	}
	if !strings.Contains(y, "target:") {
		y = "target: compose\n" + y
	}
	c, err := config.Parse([]byte(y), filepath.Join(dir, "t10.yaml"), env)
	if err != nil {
		t.Fatal(err)
	}
	p, err := Check(c, Options{})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func ok(t *testing.T, p *plan.Plan) {
	t.Helper()
	if !p.OK() {
		t.Fatalf("plan errors: %v", p.Errors)
	}
}

func hasLine(lines []string, sub string) bool {
	for _, l := range lines {
		if strings.Contains(l, sub) {
			return true
		}
	}
	return false
}

func wantError(t *testing.T, p *plan.Plan, sub string) {
	t.Helper()
	if !hasLine(p.Errors, sub) {
		t.Fatalf("want an error containing %q, got %v", sub, p.Errors)
	}
}

func modules(y string) string { return "modules:\n" + y }

// --- deploy/config ---

func TestCoreCantBeOff(t *testing.T) {
	wantError(t, mkPlan(t, modules("  core: off\n")), "core always runs")
}

func TestUnknownModuleSuggests(t *testing.T) {
	wantError(t, mkPlan(t, modules("  knowlege: on\n")), "did you mean knowledge")
}

func TestSecretLiteralRefused(t *testing.T) {
	wantError(t, mkPlan(t, modules("  core: {model_api_key: sk-live-123}\n")), "core.model_api_key is secret")
}

func TestSecretFromEnvShowsNameNotValue(t *testing.T) {
	p := mkPlan(t, modules("  core: {model_api_key: \"${LLM_API_KEY}\"}\n"))
	ok(t, p)
	var buf bytes.Buffer
	Print(&buf, p)
	if strings.Contains(buf.String(), testEnv["LLM_API_KEY"]) {
		t.Fatal("the plan printed the key's value")
	}
}

func TestUnsetKeyNamed(t *testing.T) {
	p := mkPlanEnv(t, modules("  core: {model_api_key: \"${MY_KEY}\"}\n"), nil)
	wantError(t, p, "MY_KEY isn't set")
	wantError(t, p, "core needs it")
}

func TestComposeRequiredRefWarns(t *testing.T) {
	p := mkPlanEnv(t, "", nil) // core's defaults use ${LLM_API_KEY:?...}
	ok(t, p)
	if !hasLine(p.Warnings, "LLM_API_KEY isn't set here") {
		t.Fatalf("warnings %v", p.Warnings)
	}
	// A cluster has nothing to fill ${NAME:?...} in later, so it's required there.
	k := mkPlanEnv(t, "target: kubernetes\nexpose:\n  kubernetes: {components: /tmp}\n"+modules(`  knowledge:
    vectors: qdrant
    qdrant_url: http://q
    qdrant_api_key: "${QK:?set QK}"
    embedding_url: http://e
    embedding_api_key: "${EK:-e}"
    embedding_provider_model: m
    embedding_dimensions: 3
`), nil)
	wantError(t, k, "QK isn't set")
	// And core's model settings are Compose's alone: a cluster doesn't ask for them.
	ok(t, mkPlanEnv(t, "target: kubernetes\nexpose:\n  kubernetes: {components: /tmp}\n", nil))
}

func TestProductionNeedsPublicAddresses(t *testing.T) {
	wantError(t, mkPlan(t, "mode: production\n"), "production needs public addresses")
	ok(t, mkPlan(t, "mode: production\nexpose:\n  domain: example.com\n"))
}

func TestPlanReasons(t *testing.T) {
	p := mkPlan(t, modules("  sandbox: {acknowledge: docker-socket}\n"))
	ok(t, p)
	if p.Reasons["ti"] != "needed by sandbox" || p.Reasons["gateway"] != "needed by ti" || p.Reasons["sandbox"] != "asked" {
		t.Fatalf("reasons %v", p.Reasons)
	}
	var buf bytes.Buffer
	Print(&buf, p)
	for _, want := range []string{"ti               needed by sandbox", "runs t10-agents, agent-ti", "OK"} {
		if !strings.Contains(buf.String(), want) {
			t.Fatalf("plan output lacks %q:\n%s", want, buf.String())
		}
	}
}

func TestSoftLinkWithOneEndOffIsANote(t *testing.T) {
	p := mkPlan(t, modules("  ti: on\n"))
	ok(t, p)
	if !hasLine(p.Notes, "ti has no memory tools: memory is off") {
		t.Fatalf("notes %v", p.Notes)
	}
}

func TestReleaseWithoutModuleImage(t *testing.T) {
	dir := t.TempDir()
	c, _ := config.Parse([]byte("target: compose\nrelease: small\nmodules:\n  knowledge: on\n"), filepath.Join(dir, "t10.yaml"), testEnv)
	rel, _ := fs.ReadFile(t10deploy.Releases(), release0+".yaml")
	small := strings.Replace(strings.Replace(string(rel), "release: "+release0, "release: small", 1), "  t10-knowledge:", "  #", 1)
	p, err := Check(c, Options{Releases: fstest.MapFS{"small.yaml": {Data: []byte(small)}}})
	if err != nil {
		t.Fatal(err)
	}
	wantError(t, p, "release small has no t10-knowledge image")
}

// --- deploy/modules ---

func TestExternalAgentsNeeds(t *testing.T) {
	p := mkPlan(t, modules("  external-agents: on\n"))
	ok(t, p)
	for _, id := range []string{"tools", "automations", "control", "gateway"} {
		if !p.IsOn(id) || !strings.HasPrefix(p.Reasons[id], "needed by ") {
			t.Errorf("%s: %q", id, p.Reasons[id])
		}
	}
}

func TestNeededModuleTurnedOff(t *testing.T) {
	wantError(t, mkPlan(t, modules("  ti: on\n  gateway: off\n")), "ti needs gateway")
}

func TestKnowledgeAlone(t *testing.T) {
	p := mkPlan(t, modules("  knowledge: on\n"))
	ok(t, p)
	if strings.Join(p.On, ",") != "core,knowledge" {
		t.Fatalf("on %v", p.On)
	}
}

func TestConsoleNeeds(t *testing.T) {
	p := mkPlan(t, modules("  console: on\n"))
	ok(t, p)
	if !p.IsOn("control") || !p.IsOn("gateway") {
		t.Fatalf("on %v", p.On)
	}
}

func TestSettingChecks(t *testing.T) {
	wantError(t, mkPlanEnv(t, modules("  voice: {speech_api_key: \"${MY_SPEECH_KEY}\"}\n"), testEnv), "MY_SPEECH_KEY isn't set")
	ok(t, mkPlanEnv(t, "", testEnv)) // voice off: its settings aren't checked
	wantError(t, mkPlan(t, modules("  knowledge: {vectors: qdrant}\n")), "knowledge.qdrant_url is required when vectors is qdrant")
	wantError(t, mkPlan(t, modules("  voice: {stt: whisper}\n")), "want one of openai, qwen")
	wantError(t, mkPlan(t, modules("  voice: {sst: openai}\n")), "did you mean stt")
}

func TestSandboxAcknowledgement(t *testing.T) {
	wantError(t, mkPlan(t, modules("  sandbox: on\n")), "acknowledge: docker-socket")
	wantError(t, mkPlan(t, "mode: production\nexpose: {domain: example.com}\n"+modules("  sandbox: {acknowledge: docker-socket}\n")), "allow_in_production")
	ok(t, mkPlan(t, "target: kubernetes\nexpose:\n  kubernetes: {components: /tmp}\n"+modules("  sandbox: on\n")))
}

func TestModulePathsAndClash(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "ops.yaml"), []byte("id: ops\ntitle: Ops\nrequires: [console]\n"), 0o644)
	c, _ := config.Parse([]byte("target: compose\nrelease: "+release0+"\nmodule_paths: ["+dir+"]\nmodules:\n  ops: on\n"), filepath.Join(t.TempDir(), "t10.yaml"), testEnv)
	p, err := Check(c, Options{})
	if err != nil {
		t.Fatal(err)
	}
	ok(t, p)
	if p.Reasons["console"] != "needed by ops" || !p.IsOn("gateway") {
		t.Fatalf("reasons %v", p.Reasons)
	}
	os.WriteFile(filepath.Join(dir, "knowledge.yaml"), []byte("id: knowledge\n"), 0o644)
	if _, err := Check(c, Options{}); err == nil || !strings.Contains(err.Error(), "module knowledge is in both") {
		t.Fatalf("got %v", err)
	}
}

func TestCatalogHasModules(t *testing.T) {
	cat, err := catalog.Load(t10deploy.Modules())
	if err != nil {
		t.Fatal(err)
	}
	want := "core,gateway,control,tools,ti,knowledge,memory,automations,sandbox,voice,console,external-agents"
	if got := strings.Join(cat.IDs(), ","); got != want {
		t.Fatalf("catalog %s\nwant    %s", got, want)
	}
	needs := map[string]string{"gateway": "core", "control": "core,gateway", "tools": "core,gateway", "ti": "core,gateway",
		"knowledge": "core", "memory": "core", "automations": "core", "sandbox": "core,ti", "voice": "core",
		"console": "core,control", "external-agents": "core,tools,automations,control"}
	for id, n := range needs {
		if got := strings.Join(cat.Modules[id].Needs(), ","); got != n {
			t.Errorf("%s needs %s, want %s", id, got, n)
		}
	}
}

func TestCycleRefused(t *testing.T) {
	_, err := catalog.Load(fstest.MapFS{
		"core.yaml": {Data: []byte("id: core\n")},
		"a.yaml":    {Data: []byte("id: a\nrequires: [b]\n")},
		"b.yaml":    {Data: []byte("id: b\nrequires: [a]\n")},
	})
	if err == nil || !strings.Contains(err.Error(), "need each other") {
		t.Fatalf("got %v", err)
	}
}

func TestMalformedModuleNamesFileAndKey(t *testing.T) {
	_, err := catalog.Load(fstest.MapFS{"core.yaml": {Data: []byte("id: core\nservcies: {}\n")}})
	if err == nil || !strings.Contains(err.Error(), "core.yaml") || !strings.Contains(err.Error(), "servcies") {
		t.Fatalf("got %v", err)
	}
}

// --- wiring, on the compose target ---

func render(t *testing.T, p *plan.Plan) (*compose.Result, *wire.Wire) {
	t.Helper()
	ok(t, p)
	store := secrets.Local()
	state := t.TempDir()
	if p.Config.Mode == "production" {
		var err error
		if store, err = secrets.Open(state, false); err != nil {
			t.Fatal(err)
		}
	}
	w := wire.New(p, store, "./config/"+p.Config.Name)
	res, err := compose.Render(w, compose.Options{OutDir: p.Config.Dir, File: "compose.yml", StateDir: state})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Save(); err != nil {
		t.Fatal(err)
	}
	return res, w
}

func env(t *testing.T, w *wire.Wire, svc string) map[string]string {
	t.Helper()
	vars, err := w.Env(svc)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, v := range vars {
		out[v.Key.Value] = v.Value.Text
	}
	return out
}

func TestWorkbenchModules(t *testing.T) {
	_, w := render(t, mkPlan(t, modules("  knowledge: on\n")))
	got := env(t, w, "workbench")["MODULE_URLS"]
	if got != "collab=http://t10-collab:8082,knowledge=http://t10-knowledge:18050" {
		t.Fatalf("MODULE_URLS %s", got)
	}
}

func TestTiToolsFollowServers(t *testing.T) {
	res, w := render(t, mkPlan(t, modules("  ti: on\n  knowledge: on\n")))
	e := env(t, w, "agent-ti")
	if e["KNOWLEDGE_MCP_URL"] != "http://t10-knowledge:18050/mcp" {
		t.Fatalf("KNOWLEDGE_MCP_URL %q", e["KNOWLEDGE_MCP_URL"])
	}
	for _, k := range []string{"MEMORY_MCP_URL", "WORKSPACE_MCP_URL"} {
		if _, ok := e[k]; ok {
			t.Errorf("%s set with its module off", k)
		}
	}
	if e["GRANT_AUDIENCES"] != "agent-ti,t10-collab,t10-knowledge,ai-gateway-llm" {
		t.Fatalf("audiences %s", e["GRANT_AUDIENCES"])
	}
	if strings.Contains(e["GRANT_ACTIONS"], "memory:") || strings.Contains(e["GRANT_ACTIONS"], "workspace:") || !strings.Contains(e["GRANT_ACTIONS"], "knowledge:read") {
		t.Fatalf("actions %s", e["GRANT_ACTIONS"])
	}
	// The same grant in auth-server's clients.yaml.
	clients := file(t, res, "clients.yaml")
	if !strings.Contains(clients, "- name: agent-ti") ||
		!strings.Contains(clients, "audiences: [agent-ti, t10-collab, t10-knowledge, ai-gateway-llm]") {
		t.Fatalf("clients.yaml:\n%s", clients)
	}
	for _, a := range strings.Split(e["GRANT_ACTIONS"], ",") {
		if !strings.Contains(clients, a) {
			t.Errorf("clients.yaml lacks %s", a)
		}
	}
}

func file(t *testing.T, res *compose.Result, name string) string {
	t.Helper()
	for _, f := range res.Files {
		if filepath.Base(f.Name) == name {
			return string(f.Data)
		}
	}
	t.Fatalf("no file %s", name)
	return ""
}

func TestDatabasesAndSeed(t *testing.T) {
	res, w := render(t, mkPlan(t, ""))
	if strings.Contains(file(t, res, "init-db.sql"), "knowledge") {
		t.Fatal("knowledge database with knowledge off")
	}
	if _, ok := env(t, w, "seed")["T10_KNOWLEDGE_SECRET"]; ok {
		t.Fatal("knowledge secret with knowledge off")
	}
	if !strings.Contains(string(res.Compose), "T10_COLLAB_SECRET") || strings.Contains(string(res.Compose), "T10_KNOWLEDGE_SECRET") {
		t.Fatal("seed's accounts")
	}
}

func TestAutomationsAndCollab(t *testing.T) {
	_, w := render(t, mkPlan(t, modules("  automations: on\n")))
	if env(t, w, "t10-collab")["AUTOMATIONS_URL"] != "http://t10-automations:18030" {
		t.Fatal("collab's AUTOMATIONS_URL")
	}
	if env(t, w, "t10-automations")["RUN_RESULTS"] != "collab=http://t10-collab:8082" {
		t.Fatal("RUN_RESULTS")
	}
	// Collab reads automations' feed of module events, and automations lets it.
	if got := env(t, w, "t10-collab")["EVENTS_FEED_URL"]; got != "http://t10-automations:18030/internal/v1/events" {
		t.Fatalf("collab's EVENTS_FEED_URL: %q", got)
	}
	if got := env(t, w, "t10-automations")["EVENT_READERS"]; got != "t10-collab" {
		t.Fatalf("EVENT_READERS: %q", got)
	}
	// Without automations collab has no feed to read, so it offers no event triggers.
	_, off := render(t, mkPlan(t, ""))
	if got, ok := env(t, off, "t10-collab")["EVENTS_FEED_URL"]; ok {
		t.Fatalf("EVENTS_FEED_URL without automations: %q", got)
	}
	if env(t, w, "t10-automations")["AGENT_URL"] != "http://agent-pi:9800/agent" {
		t.Fatalf("AGENT_URL without the gateway: %s", env(t, w, "t10-automations")["AGENT_URL"])
	}
}

// auth-server refuses a consent naming any action or audience clients.yaml
// doesn't allow t10-automations, so what the service asks for stays within what
// its runtime has, whichever modules are on.
func TestAutomationsConsentsAreAllowed(t *testing.T) {
	for _, on := range []string{
		"",
		"  gateway: on\n  control: on\n  ti: on\n  knowledge: on\n  voice: on\n  console: on\n",
		"  gateway: on\n  control: on\n  ti: on\n  memory: on\n",
		"  tools: on\n  control: on\n  ti: on\n  memory: on\n  external-agents: on\n",
		"  gateway: on\n  control: on\n  ti: on\n  memory: on\n  sandbox: {acknowledge: docker-socket}\n",
	} {
		_, w := render(t, mkPlan(t, modules("  automations: on\n"+on)))
		actions, audiences, err := w.RuntimeGrant("t10-automations")
		if err != nil {
			t.Fatal(err)
		}
		e := env(t, w, "t10-automations")
		within := func(name string, allowed []string) {
			t.Helper()
			if e[name] == "" {
				t.Fatalf("%s is unset, so the service's own default applies, with %q", name, on)
			}
			for _, one := range strings.Split(e[name], ",") {
				if !slices.Contains(allowed, one) {
					t.Errorf("%s asks for %s, which clients.yaml doesn't allow, with %q", name, one, on)
				}
			}
		}
		within("AUTOMATION_AUDIENCES", audiences)
		within("AGENT_ACCOUNT_ACTIONS", actions)
		if got := strings.Contains(e["AGENT_ACCOUNT_ACTIONS"], "workspace:use"); got != strings.Contains(on, "sandbox") {
			t.Errorf("workspace:use %v with %q", got, on)
		}
	}
}

// Collab derives each code host hook's secret from CODE_HOOK_KEY: a fixed dev
// value locally, a generated one in production.
func TestCollabCodeHookKey(t *testing.T) {
	_, w := render(t, mkPlan(t, ""))
	if got := env(t, w, "t10-collab")["CODE_HOOK_KEY"]; got != "dev-only-t10-collab-code-hooks-key-change-me" {
		t.Fatalf("local CODE_HOOK_KEY %q", got)
	}
	_, w = render(t, mkPlan(t, "mode: production\nexpose:\n  domain: example.com\n"))
	if got := env(t, w, "t10-collab")["CODE_HOOK_KEY"]; got == "" || strings.HasPrefix(got, "dev-only") {
		t.Fatalf("production CODE_HOOK_KEY %q", got)
	}
}

func TestMemoryWithoutTi(t *testing.T) {
	_, w := render(t, mkPlan(t, modules("  memory: on\n")))
	if !strings.Contains(env(t, w, "workbench")["MODULE_URLS"], "memory=") || env(t, w, "t10-collab")["GROUP_READERS"] != "t10-memory" {
		t.Fatal("memory's links")
	}
	// Pi reaches memory only through the tool gateway's /mcp/modules, which is off here.
	if e := env(t, w, "agent-pi"); e["MODULES_MCP_URL"] != "" || e["TOOLS_URL"] != "" {
		t.Fatalf("agent-pi has a modules route with no tool gateway: %v", e)
	}
}

// A call goes to the router, which places it on a pool that takes calls;
// without the gateway, to the default harness.
func TestVoiceAgentURL(t *testing.T) {
	_, w := render(t, mkPlan(t, modules("  voice: on\n  ti: on\n")))
	e := env(t, w, "t10-livekit-agent")
	if e["AGENT_URL"] != "http://ai-gateway-agent:18090/agent" || e["AGENT_URLS"] != "" || e["AGENT_PI_URL"] != "" {
		t.Fatalf("%v", e)
	}
	// ai-gateway-agent takes only tokens that name it, so a call's grant does.
	clients, err := w.ClientsYAML()
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?s)- name: t10-livekit-agent\n.*?audiences: \[ai-gateway,`).Match(clients) {
		t.Fatalf("the voice runtime's audiences lack ai-gateway:\n%s", clients)
	}
	_, w = render(t, mkPlan(t, modules("  voice: on\n  gateway: off\n  tools: off\n  control: off\n")))
	if got := env(t, w, "t10-livekit-agent")["AGENT_URL"]; got != "http://agent-pi:9800/agent" {
		t.Fatalf("AGENT_URL %s", got)
	}
}

// opsAddOn is an add-on that reads audit, as t10-ops' module file does.
func opsAddOn(t *testing.T) string {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "ops.yaml"), []byte(`id: ops
requires: [console]
secrets:
  t10_ops: {shape: hex, dev: dev-only-ops}
accounts:
  - {seed_env: T10_OPS_SECRET, secret: t10_ops}
provides:
  lists:
    audit_readers: [t10-ops]
`), 0o644)
	return dir
}

func addOnPlan(t *testing.T, dir, mods string) *plan.Plan {
	c, err := config.Parse([]byte("target: compose\nrelease: "+release0+"\nmodule_paths: ["+dir+"]\nmodules:\n"+mods), filepath.Join(t.TempDir(), "t10.yaml"), testEnv)
	if err != nil {
		t.Fatal(err)
	}
	p, err := Check(c, Options{})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// deploy/modules: the console learns t10-automations' address with external
// agents on, and is one of its audit readers.
func TestConsoleLearnsExternalAgents(t *testing.T) {
	_, w := render(t, mkPlan(t, modules("  console: on\n  external-agents: on\n")))
	if got := env(t, w, "t10-console")["AUTOMATIONS_URL"]; got != "http://t10-automations:18030" {
		t.Errorf("t10-console AUTOMATIONS_URL %q", got)
	}
	if got := env(t, w, "t10-automations")["AUDIT_READERS"]; got != "t10-console" {
		t.Errorf("t10-automations AUDIT_READERS %q", got)
	}
	// Without external agents the console has nothing to show; without the
	// console, t10-automations doesn't admit it.
	_, w = render(t, mkPlan(t, modules("  console: on\n  automations: on\n")))
	if got, ok := env(t, w, "t10-console")["AUTOMATIONS_URL"]; ok {
		t.Errorf("t10-console has AUTOMATIONS_URL %q with external agents off", got)
	}
	_, w = render(t, mkPlan(t, modules("  external-agents: on\n")))
	if got := env(t, w, "t10-automations")["AUDIT_READERS"]; strings.Contains(got, "t10-console") {
		t.Errorf("t10-automations AUDIT_READERS %q with console off", got)
	}
}

// deploy/modules: "The console learns the sandbox's address".
func TestConsoleLearnsTheSandbox(t *testing.T) {
	sandbox := "  sandbox: {network: \"off\", acknowledge: docker-socket}\n"
	_, w := render(t, mkPlan(t, modules("  console: on\n"+sandbox)))
	if got := env(t, w, "t10-console")["SANDBOX_URL"]; got != "http://t10-sandbox:18260" {
		t.Errorf("t10-console SANDBOX_URL %q", got)
	}
	if got := env(t, w, "t10-sandbox")["AUDIT_READERS"]; got != "t10-console" {
		t.Errorf("t10-sandbox AUDIT_READERS %q", got)
	}
	// Either off, neither names the other.
	_, w = render(t, mkPlan(t, modules("  console: on\n")))
	if got, ok := env(t, w, "t10-console")["SANDBOX_URL"]; ok {
		t.Errorf("t10-console has SANDBOX_URL %q with sandbox off", got)
	}
	_, w = render(t, mkPlan(t, modules(sandbox)))
	if got := env(t, w, "t10-sandbox")["AUDIT_READERS"]; strings.Contains(got, "t10-console") {
		t.Errorf("t10-sandbox AUDIT_READERS %q with console off", got)
	}
}

// service-access: "A deployment without t10-ops" and "The add-on turned on".
func TestReadersListsFollowTheModulesOn(t *testing.T) {
	dir := opsAddOn(t)
	full := "  console: on\n  tools: on\n  automations: on\n  sandbox: {network: \"off\", acknowledge: docker-socket}\n"
	readers := []struct{ svc, key string }{
		{"t10-collab", "AUDIT_READERS"}, {"t10-automations", "AUDIT_READERS"}, {"ai-gateway-llm", "AUDIT_READERS"},
		{"ai-gateway-tools", "AUDIT_READERS"}, {"t10-sandbox", "AUDIT_READERS"},
	}
	_, w := render(t, addOnPlan(t, dir, full))
	for _, r := range readers {
		if strings.Contains(env(t, w, r.svc)[r.key], "t10-ops") {
			t.Errorf("%s %s names t10-ops with ops off", r.svc, r.key)
		}
	}
	if got := env(t, w, "ai-gateway-llm")["AUDIT_CONTENT_READERS"]; got != "t10-console" {
		t.Errorf("AUDIT_CONTENT_READERS %q", got)
	}
	if got := env(t, w, "t10-sandbox")["AUDIT_READERS"]; got != "t10-console" {
		t.Errorf("sandbox AUDIT_READERS %q", got)
	}
	before, _ := w.Accounts()

	_, w = render(t, addOnPlan(t, dir, full+"  ops: on\n"))
	for _, r := range readers {
		if got := env(t, w, r.svc)[r.key]; !strings.Contains(got, "t10-ops") {
			t.Errorf("%s %s = %q, want t10-ops on it", r.svc, r.key, got)
		}
	}
	if got := env(t, w, "ai-gateway-llm")["AUDIT_CONTENT_READERS"]; got != "t10-console" {
		t.Errorf("t10-ops is a facts reader only: AUDIT_CONTENT_READERS %q", got)
	}
	if got := env(t, w, "t10-sandbox")["AUDIT_READERS"]; got != "t10-ops,t10-console" {
		t.Errorf("sandbox AUDIT_READERS %q", got)
	}
	// No secret for it beyond its own client secret.
	after, _ := w.Accounts()
	added := slices.IndexFunc(after, func(e wire.EnvVar) bool { return e.Key.Value == "T10_OPS_SECRET" })
	if len(after) != len(before)+1 || added < 0 {
		t.Errorf("accounts went from %d to %d", len(before), len(after))
	}
	for _, svc := range w.Services() {
		for k := range env(t, w, svc) {
			if strings.HasSuffix(k, "_KEY") && strings.HasPrefix(k, "AUDIT_") {
				t.Errorf("%s still has %s", svc, k)
			}
		}
	}
}

// module-events: "Knowledge turned off".
func TestEventSources(t *testing.T) {
	for _, mods := range []string{"  automations: on\n", "  automations: on\n  knowledge: on\n"} {
		_, w := render(t, mkPlan(t, modules(mods)))
		if got := env(t, w, "t10-automations")["EVENT_SOURCES"]; got != "t10-collab=collab:work" {
			t.Errorf("%sEVENT_SOURCES %q", mods, got)
		}
	}
}

func TestServiceAccounts(t *testing.T) {
	_, w := render(t, mkPlan(t, modules("  console: on\n  tools: on\n")))
	accounts, _ := w.Accounts()
	seeded := map[string]string{}
	for _, a := range accounts {
		seeded[a.Key.Value] = a.Value.Text
	}
	// The console's service account is its sign-in client; control has its own.
	if seeded["T10_CONSOLE_SECRET"] == "" || seeded["T10_CONSOLE_SECRET"] != env(t, w, "t10-console")["AUTH_CLIENT_SECRET"] {
		t.Errorf("console's account: %v", seeded)
	}
	if seeded["T10_AGENT_CONTROL_SECRET"] == "" || seeded["T10_AGENT_CONTROL_SECRET"] != env(t, w, "t10-agent-control")["AUTH_CLIENT_SECRET"] {
		t.Errorf("control's account: %v", seeded)
	}
	if got := env(t, w, "ai-gateway-llm")["MODEL_KEY_CHECKERS"]; got != "t10-agent-control" {
		t.Errorf("MODEL_KEY_CHECKERS %q", got)
	}
	if got := env(t, w, "t10-console")["MODEL_GATEWAY_URL"]; got != "http://ai-gateway-llm:18080" {
		t.Errorf("console MODEL_GATEWAY_URL %q", got)
	}
	for _, svc := range []string{"ai-gateway-llm", "ai-gateway-agent", "ai-gateway-tools"} {
		if env(t, w, svc)["AUTH_CLIENT_SECRET"] == "" {
			t.Errorf("%s has no AUTH_CLIENT_SECRET", svc)
		}
	}
}

// Pi reaches its tools through the gateway when tools is on, so it may be customized.
func TestPiThroughTheToolGateway(t *testing.T) {
	_, w := render(t, mkPlan(t, modules("  control: on\n  tools: on\n  knowledge: on\n")))
	e := env(t, w, "agent-pi")
	if e["COLLAB_MCP_URL"] != "http://ai-gateway-tools:18095/mcp/collab" || e["KNOWLEDGE_MCP_URL"] != "http://ai-gateway-tools:18095/mcp/knowledge" || e["TOOLS_URL"] != "http://ai-gateway-tools:18095" {
		t.Fatalf("%v", e)
	}
	clients, err := w.ClientsYAML()
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Runtimes []struct {
			Name         string `yaml:"name"`
			ToolAudience string `yaml:"tool_audience"`
		} `yaml:"runtimes"`
	}
	yaml.Unmarshal(clients, &doc)
	found := false
	for _, r := range doc.Runtimes {
		if r.Name == "agent-pi" {
			found = r.ToolAudience == "ai-gateway-tools"
		}
	}
	if !found {
		t.Errorf("agent-pi's runtime has no tool_audience:\n%s", clients)
	}
	routes, err := w.RoutesJSON()
	if err != nil {
		t.Fatal(err)
	}
	var r struct {
		Pools map[string]struct {
			Capabilities    []string `json:"capabilities"`
			ToolsViaGateway bool     `json:"tools_via_gateway"`
		} `json:"pools"`
		Agents map[string]struct {
			TenantAgents struct {
				Customize bool `json:"customize"`
			} `json:"tenant_agents"`
		} `json:"agents"`
	}
	if err := json.Unmarshal(routes, &r); err != nil {
		t.Fatal(err)
	}
	pool := r.Pools["assistant"]
	if !pool.ToolsViaGateway || !slices.Contains(pool.Capabilities, "tenant_config") || !r.Agents["assistant"].TenantAgents.Customize {
		t.Fatalf("assistant without tools via the gateway:\n%s", routes)
	}

	// Without the tool gateway, Pi calls its servers directly and isn't customizable.
	_, w = render(t, mkPlan(t, modules("  control: on\n  tools: off\n  knowledge: on\n")))
	routes, _ = w.RoutesJSON()
	if strings.Contains(string(routes), "tools_via_gateway") || strings.Contains(string(routes), "customize") {
		t.Fatalf("%s", routes)
	}
	if got := env(t, w, "agent-pi")["COLLAB_MCP_URL"]; got != "http://t10-collab:8082/mcp" {
		t.Fatalf("COLLAB_MCP_URL %s", got)
	}
}

func TestToolsGateway(t *testing.T) {
	_, w := render(t, mkPlan(t, modules("  ti: on\n  knowledge: on\n  memory: on\n  tools: on\n")))
	e := env(t, w, "agent-ti")
	if e["COLLAB_MCP_URL"] != "http://ai-gateway-tools:18095/mcp/collab" || e["KNOWLEDGE_MCP_URL"] != "http://ai-gateway-tools:18095/mcp/knowledge" {
		t.Fatalf("%v", e)
	}
	if e["MEMORY_MCP_URL"] != "" || e["MEMORY_MCP_SERVER"] != "modules" || e["MODULES_MCP_URL"] != "http://ai-gateway-tools:18095/mcp/modules" {
		t.Fatalf("memory through /mcp/modules: %v", e)
	}
	ts := env(t, w, "ai-gateway-tools")["TOOL_SERVERS"]
	if ts != "collab=t10-collab@http://t10-collab:8082/mcp,knowledge=t10-knowledge@http://t10-knowledge:18050/mcp,memory=t10-memory@http://t10-memory:18250/mcp" {
		t.Fatalf("TOOL_SERVERS %s", ts)
	}
	if env(t, w, "auth-server")["AUTH_TOOL_GATEWAY"] != "true" {
		t.Fatal("AUTH_TOOL_GATEWAY")
	}
}

// A first install's catalog: tenants may bind checks to Ti, and a teammate's empty tool list still lets the harness
// read its memory.
func TestTiCatalogEntry(t *testing.T) {
	_, w := render(t, mkPlan(t, modules("  control: on\n  tools: on\n  memory: on\n  automations: on\n  ti: on\n")))
	routes, err := w.RoutesJSON()
	if err != nil {
		t.Fatal(err)
	}
	var r struct {
		Pools map[string]struct {
			Capabilities []string `json:"capabilities"`
		} `json:"pools"`
		Agents map[string]struct {
			TenantAgents struct {
				Hooks             []string `json:"hooks"`
				TeammateKeepTools []string `json:"teammate_keep_tools"`
			} `json:"tenant_agents"`
		} `json:"agents"`
	}
	if err := json.Unmarshal(routes, &r); err != nil {
		t.Fatal(err)
	}
	entry := r.Agents["ti"].TenantAgents
	if !slices.Contains(r.Pools["ti"].Capabilities, "tenant_answer_hooks") || !slices.Equal(entry.Hooks, []string{"before_tool_call", "before_prompt", "on_final_answer"}) {
		t.Errorf("no tenant hooks on Ti:\n%s", routes)
	}
	if !slices.Contains(entry.TeammateKeepTools, "memory:memory_context") {
		t.Errorf("teammates run without memory:\n%s", routes)
	}

	// Without a tool gateway Ti can't ask a check, so nothing offers one.
	_, w = render(t, mkPlan(t, modules("  gateway: on\n  control: on\n  ti: on\n")))
	if routes, err = w.RoutesJSON(); err != nil || strings.Contains(string(routes), "hooks") || !strings.Contains(string(routes), "memory_context") {
		t.Errorf("%v\n%s", err, routes)
	}
}

func TestLightCallsProviderDirectly(t *testing.T) {
	_, w := render(t, mkPlan(t, ""))
	e := env(t, w, "agent-pi")
	if e["LLM_IDENTITY_HEADERS"] != "none" || !strings.HasPrefix(e["LLM_BASE_URL"], "${LLM_BASE_URL") {
		t.Fatalf("%v", e)
	}
	_, w = render(t, mkPlan(t, modules("  gateway: on\n")))
	e = env(t, w, "agent-pi")
	if e["LLM_IDENTITY_HEADERS"] != "gateway" || e["LLM_BASE_URL"] != "http://ai-gateway-llm:18080/v1" {
		t.Fatalf("%v", e)
	}
	if env(t, w, "workbench")["AGENT_URLS"] != "assistant=http://ai-gateway-agent:18090" {
		t.Fatal("workbench through the router")
	}
}

func TestTimeZoneReachesTheAgents(t *testing.T) {
	_, w := render(t, mkPlan(t, modules("  core: {time_zone: America/New_York}\n  ti: on\n")))
	pi, ti := env(t, w, "agent-pi"), env(t, w, "agent-ti")
	if pi["BUSINESS_TIME_ZONE"] != "America/New_York" || ti["BUSINESS_TIME_ZONE"] != "America/New_York" || ti["GREETING_TIME_ZONE"] != "America/New_York" {
		t.Fatalf("set: pi %q, ti %q %q", pi["BUSINESS_TIME_ZONE"], ti["BUSINESS_TIME_ZONE"], ti["GREETING_TIME_ZONE"])
	}
	_, w = render(t, mkPlan(t, modules("  ti: on\n")))
	if z := env(t, w, "agent-ti")["BUSINESS_TIME_ZONE"]; z != "${T10_TIME_ZONE:-Asia/Shanghai}" {
		t.Fatalf("unset: %q", z)
	}
}

func TestQdrantLink(t *testing.T) {
	envs := map[string]string{"QK": "q", "EK": "e"}
	for k, v := range testEnv {
		envs[k] = v
	}
	p := mkPlanEnv(t, modules(`  knowledge:
    vectors: qdrant
    qdrant_url: http://qdrant:6333
    qdrant_api_key: "${QK}"
    embedding_url: http://ai-gateway-llm:18080/v1
    embedding_api_key: "${EK}"
    embedding_provider_model: text-embedding-v3
    embedding_dimensions: 1024
`), envs)
	_, w := render(t, p)
	if e := env(t, w, "t10-knowledge"); e["QDRANT_URL"] != "http://qdrant:6333" || e["EMBEDDING_DIMENSIONS"] != "1024" {
		t.Fatalf("%v", e)
	}
}

// Knowledge calls {MODEL_GATEWAY_URL}/chat/completions for AI search terms, so
// the setting is the gateway's /v1, as its config says.
func TestKnowledgeModelGatewayIsV1(t *testing.T) {
	_, w := render(t, mkPlan(t, modules("  gateway: on\n  knowledge: on\n")))
	if got := env(t, w, "t10-knowledge")["MODEL_GATEWAY_URL"]; got != "http://ai-gateway-llm:18080/v1" {
		t.Fatalf("MODEL_GATEWAY_URL = %q, want ai-gateway-llm's /v1", got)
	}
}

// --- deploy/compose ---

func TestLocalRendersAreIdentical(t *testing.T) {
	y := modules("  ti: on\n  voice: on\n  console: on\n")
	a, _ := render(t, mkPlan(t, y))
	b, _ := render(t, mkPlan(t, y))
	if !bytes.Equal(a.Compose, b.Compose) {
		t.Fatal("two local renders differ")
	}
}

func TestProductionKeepsSecretsOutOfOutput(t *testing.T) {
	p := mkPlan(t, "mode: production\nexpose:\n  domain: example.com\n"+modules("  ti: on\n  console: on\n"))
	ok(t, p)
	state := t.TempDir()
	store, _ := secrets.Open(state, false)
	w := wire.New(p, store, "./config/x")
	res, err := compose.Render(w, compose.Options{OutDir: p.Config.Dir, File: "compose.yml", StateDir: state})
	if err != nil {
		t.Fatal(err)
	}
	store.Save()
	all := string(res.Compose)
	for _, f := range res.Files {
		all += string(f.Data)
	}
	for _, name := range store.Names() {
		v := store.Values[name]
		if len(v) >= 8 && strings.Contains(all, v) {
			t.Errorf("secret %s is in the output", name)
		}
	}
	if !strings.Contains(all, "env_file:") || strings.Contains(all, "ports:") {
		t.Fatal("production: secrets through env files, and no published ports")
	}
	if !strings.Contains(all, "https://t10-workbench.example.com") || !strings.Contains(all, `AUTH_DEV_MODE: "false"`) {
		t.Fatal("production addresses and dev mode")
	}
	// A second render keeps every secret.
	store2, _ := secrets.Open(state, false)
	w2 := wire.New(p, store2, "./config/x")
	if _, err := compose.Render(w2, compose.Options{OutDir: p.Config.Dir, File: "compose.yml", StateDir: state}); err != nil {
		t.Fatal(err)
	}
	for _, name := range store.Names() {
		if store2.Values[name] != store.Values[name] {
			t.Errorf("secret %s changed", name)
		}
	}
}

func TestPortOffsetAndLoopback(t *testing.T) {
	res, _ := render(t, mkPlan(t, "expose:\n  compose: {port_offset: 10000}\n"+modules("  voice: on\n")))
	c := string(res.Compose)
	if !strings.Contains(c, `"127.0.0.1:18083:8083"`) || strings.Contains(c, "28083") {
		t.Fatal("workbench on 18083")
	}
	for _, p := range []string{"127.0.0.1:8890:7880", "127.0.0.1:8891:8891", "127.0.0.1:8892:8892/udp"} {
		if !strings.Contains(c, p) {
			t.Errorf("LiveKit port %s", p)
		}
	}
	if strings.Contains(c, "|| exit 0") {
		t.Fatal("a healthcheck that can't fail")
	}
}

// allCombinations renders every valid combination of the catalog's modules on
// a target and calls check on each.
func allCombinations(t *testing.T, target string, check func(*plan.Plan, *wire.Wire, string)) int {
	cat, _ := catalog.Load(t10deploy.Modules())
	var optional []string
	for _, id := range cat.IDs() {
		if id != catalog.Core {
			optional = append(optional, id)
		}
	}
	seen := map[string]bool{}
	n := 0
	for mask := 0; mask < 1<<len(optional); mask++ {
		var y strings.Builder
		y.WriteString("modules:\n")
		for i, id := range optional {
			if mask&(1<<i) != 0 {
				switch id {
				case "sandbox":
					y.WriteString("  sandbox: {acknowledge: docker-socket}\n")
				default:
					y.WriteString("  " + id + ": on\n")
				}
			}
		}
		head := ""
		if target == "kubernetes" {
			head = "target: kubernetes\nexpose:\n  kubernetes: {components: /tmp}\n"
		}
		p := mkPlan(t, head+y.String())
		if !p.OK() {
			t.Fatalf("plan: %v", p.Errors)
		}
		key := strings.Join(p.On, ",")
		if seen[key] {
			continue
		}
		seen[key] = true
		n++
		w := wire.New(p, secrets.Local(), "./config/x")
		check(p, w, key)
	}
	return n
}

func TestNoDanglingNames(t *testing.T) {
	for _, target := range []string{"compose", "kubernetes"} {
		n := allCombinations(t, target, func(p *plan.Plan, w *wire.Wire, key string) {
			for _, svc := range w.Services() {
				vars, err := w.Env(svc)
				if err != nil {
					t.Fatalf("%s: %v", key, err)
				}
				for _, v := range vars {
					for _, h := range wire.HostsIn(v.Value.Text) {
						if !w.Has(h) {
							t.Errorf("%s [%s]: %s's %s names %s, which doesn't run", target, key, svc, v.Key.Value, h)
						}
					}
				}
			}
		})
		if n < 100 {
			t.Fatalf("%s: only %d combinations", target, n)
		}
	}
}

// RequiredEnv is the catalog test of "module files agree with the services":
// every setting a service needs to start is in its rendered environment.
func requiredEnvMissing(w *wire.Wire) []string {
	var out []string
	for _, name := range w.Services() {
		s := w.Service(name)
		vars, _ := w.Env(name)
		have := map[string]bool{}
		for _, v := range vars {
			if v.Value.Text != "" {
				have[v.Key.Value] = true
			}
		}
		for _, req := range s.RequiredEnv {
			if !have[req] {
				out = append(out, name+" "+req)
			}
		}
	}
	sort.Strings(out)
	return out
}

func TestModulesAloneHaveRequiredEnv(t *testing.T) {
	cat, _ := catalog.Load(t10deploy.Modules())
	for _, target := range []string{"compose", "kubernetes"} {
		for _, id := range cat.IDs() {
			y := "modules:\n  " + id + ": on\n"
			if id == "sandbox" {
				y = "modules:\n  sandbox: {acknowledge: docker-socket}\n"
			}
			if target == "kubernetes" {
				y = "target: kubernetes\nexpose:\n  kubernetes: {components: /tmp}\n" + y
			}
			p := mkPlan(t, y)
			ok(t, p)
			if m := requiredEnvMissing(wire.New(p, secrets.Local(), "x")); len(m) > 0 {
				t.Errorf("%s %s: missing %v", target, id, m)
			}
		}
	}
}

func TestDroppedRequiredSettingFails(t *testing.T) {
	data, _ := fs.ReadFile(t10deploy.Modules(), "console.yaml")
	broken := strings.Replace(string(data), `      AGENT_CONTROL_URL: "{url:t10-agent-control}"`+"\n", "", 1)
	if broken == string(data) {
		t.Fatal("console.yaml changed: update this test")
	}
	files := fstest.MapFS{}
	entries, _ := fs.ReadDir(t10deploy.Modules(), ".")
	for _, e := range entries {
		if !e.IsDir() {
			d, _ := fs.ReadFile(t10deploy.Modules(), e.Name())
			files[e.Name()] = &fstest.MapFile{Data: d}
		}
	}
	files["console.yaml"] = &fstest.MapFile{Data: []byte(broken)}
	c, _ := config.Parse([]byte("target: compose\nrelease: "+release0+"\nmodules:\n  console: on\n"), filepath.Join(t.TempDir(), "t10.yaml"), testEnv)
	p, err := Check(c, Options{Catalog: []fs.FS{files}})
	if err != nil {
		t.Fatal(err)
	}
	m := requiredEnvMissing(wire.New(p, secrets.Local(), "x"))
	if len(m) != 1 || m[0] != "t10-console AGENT_CONTROL_URL" {
		t.Fatalf("missing %v", m)
	}
}

func dockerCompose(t *testing.T) bool {
	t.Helper()
	if err := exec.Command("docker", "compose", "version").Run(); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("CI needs docker compose for this test")
		}
		t.Skip("no docker compose here")
	}
	return true
}

func TestComposeConfigParses(t *testing.T) {
	dockerCompose(t)
	cat, _ := catalog.Load(t10deploy.Modules())
	configs := map[string]string{"all": "modules:\n"}
	for _, id := range cat.IDs() {
		line := "  " + id + ": on\n"
		if id == "sandbox" {
			line = "  sandbox: {acknowledge: docker-socket}\n"
		}
		configs[id] = "modules:\n" + line
		configs["all"] += line
	}
	configs["production"] = "mode: production\nexpose:\n  domain: example.com\n" +
		strings.Replace(configs["all"], "{acknowledge: docker-socket}", "{acknowledge: docker-socket, allow_in_production: true}", 1)
	for name, y := range configs {
		p := mkPlan(t, y)
		ok(t, p)
		out := t.TempDir()
		var buf bytes.Buffer
		if _, err := RenderPlan(&buf, p, Options{Out: out, State: t.TempDir()}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		cmd := exec.Command("docker", "compose", "-f", filepath.Join(out, "compose.yml"), "config", "-q")
		cmd.Env = append(os.Environ(), "LLM_BASE_URL=x", "LLM_API_KEY=y")
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%s: docker compose config: %v\n%s", name, err, b)
		}
	}
}

func TestRenderWritesNothingOnAFailedCheck(t *testing.T) {
	p := mkPlan(t, modules("  knowledge: {vectors: qdrant}\n"))
	out := filepath.Join(t.TempDir(), "out")
	var buf bytes.Buffer
	if _, err := RenderPlan(&buf, p, Options{Out: out}); err == nil {
		t.Fatal("want an error")
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatal("render wrote output despite an error")
	}
}

func TestEnvLinkForOutputElsewhere(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, ".env"), []byte("LLM_BASE_URL=x\nLLM_API_KEY=y\n"), 0o600)
	os.WriteFile(filepath.Join(dir, "t10.yaml"), []byte("target: compose\nrelease: "+release0+"\n"), 0o644)
	var buf bytes.Buffer
	if _, err := Render(&buf, Options{Config: filepath.Join(dir, "t10.yaml")}); err != nil {
		t.Fatal(err)
	}
	link, err := os.Readlink(filepath.Join(dir, ".t10", ".env"))
	if err != nil || link != "../.env" {
		t.Fatalf("link %q %v", link, err)
	}
}

// Shipped releases name every image the catalog runs.
func TestReleaseCoversCatalog(t *testing.T) {
	rel, err := release.Load(t10deploy.Releases(), release0)
	if err != nil {
		t.Fatal(err)
	}
	cat, _ := catalog.Load(t10deploy.Modules())
	for _, id := range cat.IDs() {
		for _, s := range cat.Modules[id].ServiceList() {
			if _, ok := rel.Image(s.Image); s.Image != "" && !ok {
				t.Errorf("release lacks %s (%s)", s.Image, id)
			}
		}
	}
}

func TestModulesDocCurrent(t *testing.T) {
	var buf bytes.Buffer
	if err := ModulesDoc(&buf); err != nil {
		t.Fatal(err)
	}
	have, _ := os.ReadFile("../../docs/modules.md")
	if !bytes.Equal(have, buf.Bytes()) {
		t.Fatal("docs/modules.md is out of date: go run ./cmd/t10-deploy modules --doc > docs/modules.md")
	}
}

func TestCheckFindsAHandEdit(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "t10.all.yaml")
	os.WriteFile(cfg, []byte("target: compose\nrelease: "+release0+"\nmodules:\n  ti: on\n"), 0o644)
	o := Options{Config: cfg, Out: dir, File: "compose.all.yml"}
	var buf bytes.Buffer
	if _, err := Render(&buf, o); err != nil {
		t.Fatal(err)
	}
	o.Check = true
	if _, err := Render(&buf, o); err != nil {
		t.Fatalf("fresh output reported stale: %v\n%s", err, buf.String())
	}
	path := filepath.Join(dir, "compose.all.yml")
	data, _ := os.ReadFile(path)
	os.WriteFile(path, append(data, []byte("# a hand edit\n")...), 0o644)
	buf.Reset()
	if _, err := Render(&buf, o); err == nil || !strings.Contains(buf.String(), "out of date: ") || !strings.Contains(buf.String(), "compose.all.yml") || !strings.Contains(buf.String(), "edit t10.all.yaml") {
		t.Fatalf("got %v\n%s", err, buf.String())
	}
}

// docker compose up --wait fails on a one-shot that exits unless something
// waits on it with service_completed_successfully.
func TestEveryOneShotIsWaitedOn(t *testing.T) {
	allCombinations(t, "compose", func(p *plan.Plan, w *wire.Wire, key string) {
		res, err := compose.Render(w, compose.Options{OutDir: t.TempDir(), File: "compose.yml", StateDir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Services map[string]struct {
				DependsOn map[string]struct {
					Condition string `yaml:"condition"`
				} `yaml:"depends_on"`
			} `yaml:"services"`
		}
		if err := yaml.Unmarshal(res.Compose, &doc); err != nil {
			t.Fatal(err)
		}
		for _, name := range w.Services() {
			if !w.Service(name).OneShot {
				continue
			}
			waited := false
			for _, s := range doc.Services {
				if s.DependsOn[name].Condition == "service_completed_successfully" {
					waited = true
				}
			}
			if !waited {
				t.Errorf("[%s] nothing waits on one-shot %s", key, name)
			}
		}
	})
}

// An add-on names its private image in a setting, and may add Compose configs.
func TestAddOnImageAndConfigs(t *testing.T) {
	dockerCompose(t)
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "addon.yaml"), []byte(`id: addon
requires: [console]
settings:
  image: {required: true}
  replicas: {type: number, default: 2}
services:
  addon-svc:
    image_from: image
    port: 9000
    env: {CONSOLE: "{url:t10-console}"}
    compose:
      deploy: {replicas: "{setting:replicas}"}
      configs: [{source: addon-file, target: /etc/addon.json}]
compose:
  configs:
    addon-file: {content: "{}"}
`), 0o644)
	c, _ := config.Parse([]byte("target: compose\nrelease: "+release0+"\nmodule_paths: ["+dir+"]\nmodules:\n  addon: on\n"), filepath.Join(t.TempDir(), "t10.yaml"), testEnv)
	p, _ := Check(c, Options{})
	wantError(t, p, "modules.addon.image: ")
	c, _ = config.Parse([]byte("target: compose\nrelease: "+release0+"\nmodule_paths: ["+dir+"]\nmodules:\n  addon: {image: registry.example/addon:sha-1234567}\n"), filepath.Join(t.TempDir(), "t10.yaml"), testEnv)
	p, _ = Check(c, Options{})
	ok(t, p)
	out := t.TempDir()
	var buf bytes.Buffer
	if _, err := RenderPlan(&buf, p, Options{Out: out}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(out, "compose.yml"))
	for _, want := range []string{"image: registry.example/addon:sha-1234567", "replicas: 2}", "addon-file:"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("output lacks %q:\n%s", want, data)
		}
	}
	cmd := exec.Command("docker", "compose", "-f", filepath.Join(out, "compose.yml"), "config", "-q")
	cmd.Env = append(os.Environ(), "LLM_BASE_URL=x", "LLM_API_KEY=y")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, b)
	}
}

// A service may run only on a setting's value, and name the state directory.
func TestServiceWhenAndState(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "extra.yaml"), []byte(`id: extra
settings:
  on_demand: {type: boolean, default: false}
services:
  sometimes:
    image: auth-server
    when: {on_demand: "true"}
    env: {QUOTA_FILE: "{state}/quota.env"}
`), 0o644)
	for _, tc := range []struct {
		y    string
		want bool
	}{{"  extra: on\n", false}, {"  extra: {on_demand: true}\n", true}} {
		c, _ := config.Parse([]byte("target: compose\nrelease: "+release0+"\nmodule_paths: ["+dir+"]\nmodules:\n"+tc.y), filepath.Join(t.TempDir(), "t10.yaml"), testEnv)
		p, _ := Check(c, Options{})
		ok(t, p)
		w := wire.New(p, secrets.Local(), "x")
		w.StateDir = "/state"
		if w.Has("sometimes") != tc.want {
			t.Fatalf("%q: sometimes runs = %v", tc.y, w.Has("sometimes"))
		}
		if tc.want && env(t, w, "sometimes")["QUOTA_FILE"] != "/state/quota.env" {
			t.Fatal("{state}")
		}
	}
}

// local_builds runs each pinned commit's local build, so a cluster and the
// release share one pin set.
func TestLocalBuilds(t *testing.T) {
	p := mkPlan(t, "local_builds: true\nimages: {postgres: postgres:17-alpine}\n")
	ok(t, p)
	w := wire.New(p, secrets.Local(), "x")
	if ref, _ := w.Image("workbench"); ref != "workbench:733b3d5" {
		t.Fatalf("workbench %s", ref)
	}
	if ref, _ := w.Image("postgres"); ref != "postgres:17-alpine" {
		t.Fatalf("postgres %s", ref)
	}
}

// Moving one pin in a release changes a Compose output and a cluster's alike.
func TestOnePinSet(t *testing.T) {
	rel, _ := fs.ReadFile(t10deploy.Releases(), release0+".yaml")
	moved := strings.Replace(strings.Replace(string(rel), "release: "+release0, "release: moved", 1), "workbench:sha-733b3d5", "workbench:sha-1234567", 1)
	rels := fstest.MapFS{"moved.yaml": {Data: []byte(moved)}}
	for _, y := range []string{"target: compose\n", "target: kubernetes\nlocal_builds: true\nexpose:\n  kubernetes: {components: /tmp}\n"} {
		c, _ := config.Parse([]byte(y+"release: moved\n"), filepath.Join(t.TempDir(), "t10.yaml"), testEnv)
		p, err := Check(c, Options{Releases: rels})
		if err != nil {
			t.Fatal(err)
		}
		ok(t, p)
		ref, _ := wire.New(p, secrets.Local(), "x").Image("workbench")
		if !strings.HasSuffix(ref, "1234567") {
			t.Errorf("%s: workbench %s", strings.SplitN(y, "\n", 2)[0], ref)
		}
	}
}

// Runtime sites reach t10-sandbox as SANDBOX_RUNTIME_SITES, names only, empty
// unless set: each site decides its own room (add-browser-runtime-site 10).
func TestSandboxRuntimeSites(t *testing.T) {
	hash := strings.Repeat("ab", 32)
	_, w := render(t, mkPlan(t, modules("  sandbox: {acknowledge: docker-socket, site_keys: \"mh5:"+hash+"\", runtime_sites: \"mh5\"}\n")))
	got := env(t, w, "t10-sandbox")
	if got["SANDBOX_RUNTIME_SITES"] != "mh5" || got["SANDBOX_SITE_KEYS"] != "mh5:"+hash {
		t.Fatalf("t10-sandbox env: %v", got)
	}
	if _, ok := got["SANDBOX_BROWSER_SITES"]; ok {
		t.Fatalf("the removed setting is still sent: %v", got)
	}
	_, w = render(t, mkPlan(t, modules("  sandbox: {acknowledge: docker-socket}\n")))
	if got := env(t, w, "t10-sandbox")["SANDBOX_RUNTIME_SITES"]; got != "" {
		t.Fatalf("runtime sites by default: %q", got)
	}
}

// Work items' environments (add-runtime-environments 7.1): classes given as a
// list reach t10-sandbox as JSON, with a $ escaped for Compose; hosts as names;
// collab and automations learn where t10-sandbox is, and it where they are.
func TestSandboxEnvironments(t *testing.T) {
	hash := strings.Repeat("cd", 32)
	y := modules(`  sandbox:
    acknowledge: docker-socket
    site_keys: "host1:` + hash + `"
    environment_hosts: host1
    environment_wait: 45m
    environment_classes:
      - name: macos-xcode
        system: macos
        checks: [{command: xcodebuild -version, match: "^Xcode 16"}]
      - {name: linux-build, system: linux, image: ghcr.io/example/build:1, cpu: 2, memory: 4GiB}
  external-agents: on
`)
	_, w := render(t, mkPlan(t, y))
	sb := env(t, w, "t10-sandbox")
	want := `[{"checks":[{"command":"xcodebuild -version","match":"^Xcode 16"}],"name":"macos-xcode","system":"macos"},` +
		`{"cpu":2,"image":"ghcr.io/example/build:1","memory":"4GiB","name":"linux-build","system":"linux"}]`
	if sb["SANDBOX_ENV_CLASSES"] != want {
		t.Fatalf("SANDBOX_ENV_CLASSES %s", sb["SANDBOX_ENV_CLASSES"])
	}
	if sb["SANDBOX_HOST_SITES"] != "host1" || sb["SANDBOX_ENV_WAIT"] != "45m" ||
		sb["AUTOMATIONS_URL"] != "http://t10-automations:18030" || sb["COLLAB_URL"] != "http://t10-collab:8082" ||
		sb["T10_PUBLIC_URL"] == "" {
		t.Fatalf("t10-sandbox env: %v", sb)
	}
	if c := env(t, w, "t10-collab"); c["SANDBOX_URL"] != "http://t10-sandbox:18260" || c["ITEM_STATE_READERS"] != "t10-sandbox" {
		t.Fatalf("t10-collab env: %v", c)
	}
	if a := env(t, w, "t10-automations"); a["SANDBOX_URL"] != "http://t10-sandbox:18260" {
		t.Fatalf("t10-automations env: %v", a)
	}
	if c := env(t, w, "t10-agent-control"); c["AGENT_SECRETS_KEY"] == "" {
		t.Fatalf("t10-agent-control has no AGENT_SECRETS_KEY: %v", c)
	}
	if wb := env(t, w, "workbench"); wb["LLM_URL"] != "http://ai-gateway-llm:18080" {
		t.Fatalf("workbench LLM_URL %q", wb["LLM_URL"])
	}
	// A hosted runner's run token reaches the model gateway.
	clients, err := w.ClientsYAML()
	if err != nil {
		t.Fatal(err)
	}
	_, runner, _ := strings.Cut(string(clients), "- name: t10-runner\n")
	runner, _, _ = strings.Cut(runner, "- name:")
	if !strings.Contains(runner, "model_audience: ai-gateway-llm") || !regexp.MustCompile(`audiences: \[[^\]]*ai-gateway-llm`).MatchString(runner) {
		t.Fatalf("t10-runner runtime:\n%s", runner)
	}

	// Without automations, no call routes to an environment, and none is set.
	_, w = render(t, mkPlan(t, modules("  sandbox: {acknowledge: docker-socket}\n")))
	sb = env(t, w, "t10-sandbox")
	if sb["SANDBOX_ENV_CLASSES"] != "" || sb["SANDBOX_HOST_SITES"] != "" || sb["AUTOMATIONS_URL"] != "" {
		t.Fatalf("environments by default: %v", sb)
	}
}

// A $ in a class's check is escaped on Compose, and left as it is on a cluster.
func TestSandboxEnvironmentClassesDollar(t *testing.T) {
	y := modules("  sandbox:\n    acknowledge: docker-socket\n    environment_classes: [{name: m, system: macos, checks: [{command: sw_vers, match: \"15$\"}]}]\n")
	res, _ := render(t, mkPlan(t, y))
	if !strings.Contains(string(res.Compose), `15$$`) {
		t.Fatalf("no escaped $ in compose.yml")
	}
}

// Classes must be a list, a map or JSON text.
func TestSandboxEnvironmentClassesType(t *testing.T) {
	wantError(t, mkPlan(t, modules("  sandbox: {acknowledge: docker-socket, environment_classes: 3}\n")), "environment_classes")
	wantError(t, mkPlan(t, modules("  sandbox: {acknowledge: docker-socket, environment_classes: \"[{\"}\n")), "environment_classes")
	ok(t, mkPlan(t, modules("  sandbox: {acknowledge: docker-socket, environment_classes: '[{\"name\":\"a\",\"system\":\"linux\",\"image\":\"x\"}]'}\n")))
}
