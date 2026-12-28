package app

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func okProbes() Probes {
	return Probes{
		Run: func(name string, args ...string) (string, error) {
			if len(args) > 1 && args[0] == "compose" {
				return "2.29.0", nil
			}
			return "27.0.1", nil
		},
		Listen:    func(string) error { return nil },
		FreeBytes: func(string) (uint64, bool) { return 100 << 30, true },
	}
}

func doctorConfig(t *testing.T, body string) Options {
	t.Helper()
	t.Setenv("LLM_BASE_URL", "https://provider.example/v1")
	t.Setenv("LLM_API_KEY", "synthetic-test-key")
	dir := t.TempDir()
	rels, _ := filepath.Glob("../../releases/*.yaml")
	rel := strings.TrimSuffix(filepath.Base(rels[len(rels)-1]), ".yaml")
	path := filepath.Join(dir, "t10.yaml")
	if err := os.WriteFile(path, []byte("name: doc\ntarget: compose\nrelease: "+rel+"\n"+body), 0o644); err != nil {
		t.Fatal(err)
	}
	return Options{Config: path}
}

func TestDoctorAllGood(t *testing.T) {
	var out bytes.Buffer
	if err := Doctor(&out, doctorConfig(t, ""), okProbes()); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "All checks passed") {
		t.Errorf("output:\n%s", out.String())
	}
}

func TestDoctorPortInUse(t *testing.T) {
	pr := okProbes()
	pr.Listen = func(addr string) error {
		if strings.HasSuffix(addr, ":28083") {
			return errors.New("address already in use")
		}
		return nil
	}
	var out bytes.Buffer
	err := Doctor(&out, doctorConfig(t, ""), pr)
	var exit ExitError
	if !errors.As(err, &exit) || int(exit) != 1 {
		t.Fatalf("want exit 1, got %v", err)
	}
	if !strings.Contains(out.String(), "28083") || !strings.Contains(out.String(), "workbench") {
		t.Errorf("should name the port and the service:\n%s", out.String())
	}
}

func TestDoctorMissingKey(t *testing.T) {
	o := doctorConfig(t, "modules:\n  gateway:\n    fast_model: ${DOCTOR_TEST_KEY_UNSET}\n")
	var out bytes.Buffer
	if err := Doctor(&out, o, okProbes()); err == nil {
		t.Fatalf("want a failure\n%s", out.String())
	}
	if !strings.Contains(out.String(), "DOCTOR_TEST_KEY_UNSET") {
		t.Errorf("should name the key:\n%s", out.String())
	}
}

func TestDoctorOldComposeAndNoDocker(t *testing.T) {
	pr := okProbes()
	pr.Run = func(name string, args ...string) (string, error) {
		if len(args) > 1 && args[0] == "compose" {
			return "2.20.1", nil
		}
		return "", errors.New("Cannot connect to the Docker daemon")
	}
	var out bytes.Buffer
	if err := Doctor(&out, doctorConfig(t, ""), pr); err == nil {
		t.Fatal("want failures")
	}
	for _, want := range []string{"Docker daemon", "2.24.4"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q:\n%s", want, out.String())
		}
	}
}

func TestDoctorDisk(t *testing.T) {
	pr := okProbes()
	pr.FreeBytes = func(string) (uint64, bool) { return 1 << 30, true }
	var out bytes.Buffer
	if err := Doctor(&out, doctorConfig(t, ""), pr); err == nil || !strings.Contains(out.String(), "disk") {
		t.Fatalf("want a disk failure: %v\n%s", err, out.String())
	}
}

func TestAtLeast(t *testing.T) {
	for v, want := range map[string]bool{"2.24.4": true, "2.29.0": true, "v2.24.4-desktop.1": true, "2.24.3": false, "1.29.2": false, "3.0.0": true} {
		if got := atLeast(v, MinCompose); got != want {
			t.Errorf("atLeast(%q) = %v", v, got)
		}
	}
}

func TestDoctorNoConfigSuggestsInit(t *testing.T) {
	var out bytes.Buffer
	err := Doctor(&out, Options{Config: filepath.Join(t.TempDir(), "t10.yaml")}, okProbes())
	if err == nil || !strings.Contains(out.String(), "t10-deploy init") {
		t.Fatalf("want a failure that suggests init: %v\n%s", err, out.String())
	}
}

func TestDoctorModelCredentials(t *testing.T) {
	for _, tc := range []struct {
		name, key, baseURL, want string
	}{
		{"valid", "synthetic-private-key", "https://provider.example/v1", ""},
		{"empty key", "", "https://provider.example/v1", "model_api_key"},
		{"placeholder key", "your-provider-key", "https://provider.example/v1", "model_api_key"},
		{"blank key", "   ", "https://provider.example/v1", "model_api_key"},
		{"localhost", "synthetic-private-key", "http://localhost:11434/v1", "host.docker.internal"},
		{"IPv4 loopback", "synthetic-private-key", "http://127.0.0.1:11434/v1", "host.docker.internal"},
		{"URL credentials", "synthetic-private-key", "http://user:synthetic-url-password@localhost:11434/v1", "host.docker.internal"},
		{"IPv6 loopback", "synthetic-private-key", "http://[::1]:11434/v1", "host.docker.internal"},
		{"case insensitive localhost", "synthetic-private-key", "http://LOCALHOST:11434/v1", "host.docker.internal"},
		{"container host", "synthetic-private-key", "http://host.docker.internal:11434/v1", ""},
		{"not a loopback host", "synthetic-private-key", "https://provider.example/localhost", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := doctorConfig(t, "")
			t.Setenv("LLM_API_KEY", tc.key)
			t.Setenv("LLM_BASE_URL", tc.baseURL)
			var out bytes.Buffer
			err := Doctor(&out, o, okProbes())
			if tc.want == "" {
				if err != nil || !strings.Contains(out.String(), "All checks passed") {
					t.Fatalf("want success: %v\n%s", err, out.String())
				}
			} else {
				var exit ExitError
				if !errors.As(err, &exit) || int(exit) != 1 || !strings.Contains(out.String(), tc.want) || strings.Contains(out.String(), "All checks passed") {
					t.Fatalf("want exit 1 and %q: %v\n%s", tc.want, err, out.String())
				}
			}
			if tc.key != "" && strings.TrimSpace(tc.key) != "" && strings.Contains(out.String(), tc.key) {
				t.Fatal("doctor exposed the model key")
			}
			if strings.Contains(out.String(), "synthetic-url-password") {
				t.Fatal("doctor exposed credentials embedded in a URL")
			}
		})
	}
}

func TestDoctorResolvesModelSettings(t *testing.T) {
	o := doctorConfig(t, `modules:
  core:
    model_api_key: "${DOCTOR_PROVIDER_KEY}"
    model_base_url: "${DOCTOR_PROVIDER_URL}"
  gateway: on
`)
	t.Setenv("LLM_API_KEY", "your-provider-key")
	t.Setenv("LLM_BASE_URL", "http://localhost:11434/v1")
	t.Setenv("DOCTOR_PROVIDER_KEY", "synthetic-custom-key")
	t.Setenv("DOCTOR_PROVIDER_URL", "https://provider.example/v1")
	var out bytes.Buffer
	if err := Doctor(&out, o, okProbes()); err != nil {
		t.Fatalf("valid custom settings should pass: %v\n%s", err, out.String())
	}
	if strings.Contains(out.String(), "synthetic-custom-key") {
		t.Fatal("doctor exposed the custom model key")
	}

	t.Setenv("DOCTOR_PROVIDER_URL", "http://127.0.0.1:11434/v1")
	out.Reset()
	if err := Doctor(&out, o, okProbes()); err == nil || !strings.Contains(out.String(), "host.docker.internal") {
		t.Fatalf("want custom URL loopback diagnostic: %v\n%s", err, out.String())
	}
}

func TestDoctorModelSettingsFromDotEnv(t *testing.T) {
	o := doctorConfig(t, "")
	// Unset the process variables so the .env beside the config provides the values.
	// doctorConfig already registered cleanup to restore the original environment.
	if err := os.Unsetenv("LLM_API_KEY"); err != nil {
		t.Fatal(err)
	}
	if err := os.Unsetenv("LLM_BASE_URL"); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Doctor(&out, o, okProbes()); err == nil || !strings.Contains(out.String(), "model_api_key") {
		t.Fatalf("want a missing-key diagnostic: %v\n%s", err, out.String())
	}
	out.Reset()
	envFile := filepath.Join(filepath.Dir(o.Config), ".env")
	if err := os.WriteFile(envFile, []byte("LLM_API_KEY=your-provider-key\nLLM_BASE_URL=http://localhost:11434/v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Doctor(&out, o, okProbes()); err == nil || !strings.Contains(out.String(), "model_api_key") || !strings.Contains(out.String(), "host.docker.internal") {
		t.Fatalf("want both .env diagnostics: %v\n%s", err, out.String())
	}
	if strings.Contains(out.String(), "your-provider-key") {
		t.Fatal("doctor exposed the .env key")
	}

	if err := os.WriteFile(envFile, []byte("LLM_API_KEY=synthetic-dotenv-key\nLLM_BASE_URL=https://provider.example/v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := Doctor(&out, o, okProbes()); err != nil {
		t.Fatalf("valid .env should pass: %v\n%s", err, out.String())
	}
	if strings.Contains(out.String(), "synthetic-dotenv-key") {
		t.Fatal("doctor exposed the .env key")
	}
}

func TestDoctorDoesNotCheckComposeModelOnKubernetes(t *testing.T) {
	o := doctorConfig(t, "")
	data, err := os.ReadFile(o.Config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(o.Config, []byte(strings.Replace(string(data), "target: compose", "target: kubernetes", 1)+"expose:\n  kubernetes: {components: .}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LLM_API_KEY", "your-provider-key")
	t.Setenv("LLM_BASE_URL", "http://localhost:11434/v1")
	var out bytes.Buffer
	if err := Doctor(&out, o, okProbes()); err != nil {
		t.Fatalf("Compose-only model settings should not affect Kubernetes: %v\n%s", err, out.String())
	}
	if strings.Contains(out.String(), "model_api_key") || strings.Contains(out.String(), "model_base_url") {
		t.Fatalf("unexpected model checks on Kubernetes:\n%s", out.String())
	}
}
