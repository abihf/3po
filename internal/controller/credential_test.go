package controller

import (
	"strings"
	"testing"
)

// TestProxyURLPassword checks that only a canonical http_proxy URL for the expected user yields a password. Failure
// messages name the case only: the raw URL and the password must never appear in test output.
func TestProxyURLPassword(t *testing.T) {
	valid := strings.Repeat("Ab0_-", 7) // 35 characters, within 32..128
	tests := []struct {
		name string
		raw  string
		user string
		ok   bool
	}{
		{"valid", "http://alice:" + valid + "@proxy-edge.proxy.svc.cluster.local:3128", "alice", true},
		{"minimum length", "http://alice:" + strings.Repeat("a", 32) + "@h:3128", "alice", true},
		{"maximum length", "http://alice:" + strings.Repeat("a", 128) + "@h:3128", "alice", true},
		{"too short", "http://alice:" + strings.Repeat("a", 31) + "@h:3128", "alice", false},
		{"too long", "http://alice:" + strings.Repeat("a", 129) + "@h:3128", "alice", false},
		{"invalid character", "http://alice:" + valid[:34] + ".@h:3128", "alice", false},
		{"escaped invalid character", "http://alice:" + valid[:31] + "%21@h:3128", "alice", false},
		{"wrong user", "http://bob:" + valid + "@h:3128", "alice", false},
		{"https scheme", "https://alice:" + valid + "@h:3128", "alice", false},
		{"socks scheme", "socks5://alice:" + valid + "@h:3128", "alice", false},
		{"missing password", "http://alice@h:3128", "alice", false},
		{"missing host", "http://alice:" + valid + "@", "alice", false},
		{"missing userinfo", "http://h:3128", "alice", false},
		{"malformed port", "http://alice:" + valid + "@h:%zz", "alice", false},
		{"control character", "http://alice:" + valid + "\x7f@h:3128", "alice", false},
		{"empty", "", "alice", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, ok := proxyURLPassword([]byte(tc.raw), tc.user); ok != tc.ok {
				t.Fatalf("ok = %v, want %v", ok, tc.ok)
			}
		})
	}
}
