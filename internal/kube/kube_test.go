package kube

import (
	"strings"
	"testing"
)

func TestStartCommandQuotesTheDirectory(t *testing.T) {
	got := StartCommand("/tmp/it's here/.t10/k8s")
	if !strings.Contains(got, `'/tmp/it'\''s here/.t10/k8s'`) {
		t.Fatalf("directory not shell-quoted: %s", got)
	}
	if !strings.Contains(got, "--load-restrictor LoadRestrictionsNone") || !strings.HasSuffix(got, "| kubectl apply -f -") {
		t.Fatalf("unexpected command: %s", got)
	}
}

func TestSecretsName(t *testing.T) {
	if got := SecretsName("agent-ti"); got != "t10-wired-agent-ti" {
		t.Fatalf("got %q", got)
	}
}
