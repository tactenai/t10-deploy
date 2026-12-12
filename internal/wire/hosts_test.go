package wire

import (
	"reflect"
	"testing"
)

func TestHostsIn(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"http://auth-server:8081", []string{"auth-server"}},
		{"http://auth-server.t10.svc.cluster.local:18000/x", []string{"auth-server"}},
		{"http://localhost:8081", nil}, // a public address, reached from outside
		{"b=http://t10-collab:8082 a=http://agent-pi:9800", []string{"agent-pi", "t10-collab"}},
		{"https://example.com/v1", nil}, // no port: not an in-deployment address
	}
	for _, c := range cases {
		if got := HostsIn(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("HostsIn(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}
