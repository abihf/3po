package proxyconfig

import (
	"errors"
	"strings"
	"testing"

	"github.com/abihf/3po/api/v1alpha1"
)

// testPassword is synthetic and valid for passwordRe.
const testPassword = "synthetic_password_0123456789ABCDEF"

func testServer() v1alpha1.ProxyServerSpec {
	return v1alpha1.ProxyServerSpec{
		NServers:  []string{"192.0.2.53"},
		Port:      3128,
		NSCache:   65536,
		MaxConn:   100,
		LogFormat: "L%t %C %U %N %n %E %I %O",
		Timezone:  "UTC",
	}
}

func testUser(name string, allow ...v1alpha1.ProxyUserAllow) User {
	return User{Username: name, Password: testPassword, Allow: allow}
}

var simpleAllow = v1alpha1.ProxyUserAllow{Targets: []string{"example.com"}, Ports: []string{"443"}}

// Without allow rules a user gets no users or allow line, and the config ends with deny then the listener.
func TestRenderDenyAllByDefault(t *testing.T) {
	const tail = "auth strong\ndeny *\nproxy -4 -a -p3128\n"
	for name, users := range map[string][]User{
		"no users":         nil,
		"empty allow list": {testUser("alice")},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := Render(testServer(), users)
			if err != nil {
				t.Fatalf("Render: %v", err)
			}
			if cfg := string(res.Config); !strings.HasSuffix(cfg, tail) || strings.Contains(cfg, testPassword) {
				t.Errorf("config should end with %q and carry no credential:\n%s", tail, cfg)
			}
		})
	}
}

func TestRenderAllowLine(t *testing.T) {
	cases := []struct {
		name  string
		allow v1alpha1.ProxyUserAllow
		want  string
	}{
		{
			name: "native wildmasks, CIDR, range, ports, operation and schedule",
			allow: v1alpha1.ProxyUserAllow{
				Targets:     []string{"*.example.com", "www.*", "*word*", "EXAMPLE.org.", "192.0.2.77/24", "192.0.2.1-192.0.2.20"},
				Ports:       []string{"443", "8443-8445"},
				Operations:  []string{"HTTP_CONNECT"},
				Weekdays:    []string{"1-5"},
				TimePeriods: []string{"09:00:00-17:00:00"},
			},
			want: "allow alice * *.example.com,www.*,*word*,example.org,192.0.2.0/24,192.0.2.1-192.0.2.20 443,8443-8445 HTTP_CONNECT 1-5 09:00:00-17:00:00",
		},
		{
			name:  "omitted operations, weekdays and periods use defaults",
			allow: simpleAllow,
			want:  "allow alice * example.com 443 HTTP,HTTPS * *",
		},
		{
			name:  "explicit any target and any port",
			allow: v1alpha1.ProxyUserAllow{Targets: []string{"*"}, Ports: []string{"*"}},
			want:  "allow alice * * * HTTP,HTTPS * *",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := renderAllow("alice", c.allow)
			if err != nil {
				t.Fatalf("renderAllow: %v", err)
			}
			if got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

// Users render in name order with all users lines before all allow lines, regardless of input order.
// A duplicated username is excluded entirely while other users still render.
func TestRenderOrderAndDuplicates(t *testing.T) {
	zed, bob := testUser("zed", simpleAllow), testUser("bob", simpleAllow)
	fwd, err := Render(testServer(), []User{zed, bob})
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	rev, err := Render(testServer(), []User{bob, zed})
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	cfg := string(fwd.Config)
	if cfg != string(rev.Config) {
		t.Error("output depends on input order")
	}
	if !(strings.Index(cfg, "users bob:") < strings.Index(cfg, "users zed:") &&
		strings.Index(cfg, "users zed:") < strings.Index(cfg, "allow bob ") &&
		strings.Index(cfg, "allow bob ") < strings.Index(cfg, "allow zed ")) {
		t.Errorf("unexpected user or allow order:\n%s", cfg)
	}

	dup, err := Render(testServer(), []User{testUser("alice", simpleAllow), testUser("alice", simpleAllow), bob})
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if len(dup.Excluded) != 2 || !errors.Is(dup.Excluded[0].Err, errDuplicate) || !errors.Is(dup.Excluded[1].Err, errDuplicate) {
		t.Errorf("want both alice copies excluded as duplicates, got %+v", dup.Excluded)
	}
	if dc := string(dup.Config); strings.Contains(dc, "alice") || !strings.Contains(dc, "users bob:") {
		t.Errorf("duplicate alice must not render and bob must:\n%s", dc)
	}
}

// Fail closed: an invalid rule excludes its user, so no users or allow line is emitted for them.
func TestRenderFailsClosedOnInvalidRule(t *testing.T) {
	cases := []struct {
		name  string
		allow v1alpha1.ProxyUserAllow
	}{
		{"directive injection", v1alpha1.ProxyUserAllow{Targets: []string{"example.com\nallow * * *"}, Ports: []string{"443"}}},
		{"mixed star in targets", v1alpha1.ProxyUserAllow{Targets: []string{"*", "example.com"}, Ports: []string{"443"}}},
		{"reversed port range", v1alpha1.ProxyUserAllow{Targets: []string{"example.com"}, Ports: []string{"443-80"}}},
		{"empty weekdays", v1alpha1.ProxyUserAllow{Targets: []string{"example.com"}, Ports: []string{"443"}, Weekdays: []string{}}},
		{"unsupported operation", v1alpha1.ProxyUserAllow{Targets: []string{"example.com"}, Ports: []string{"443"}, Operations: []string{"HTTP_FOO"}}},
		{"reversed time window", v1alpha1.ProxyUserAllow{Targets: []string{"example.com"}, Ports: []string{"443"}, TimePeriods: []string{"17:00:00-09:00:00"}}},
		{"malformed wildmask", v1alpha1.ProxyUserAllow{Targets: []string{"foo.*.example.com"}, Ports: []string{"443"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res, err := Render(testServer(), []User{testUser("alice", c.allow)})
			if err != nil {
				t.Fatalf("Render: %v", err)
			}
			if len(res.Excluded) != 1 || res.Excluded[0].Username != "alice" {
				t.Fatalf("want alice excluded, got %+v", res.Excluded)
			}
			if cfg := string(res.Config); strings.Contains(cfg, "allow ") || strings.Contains(cfg, "users ") {
				t.Errorf("invalid rule leaked access lines:\n%s", cfg)
			}
		})
	}
}

func TestPOSIXTimezone(t *testing.T) {
	for in, want := range map[string]string{
		"":       "UTC0",
		"UTC":    "UTC0",
		"+05:30": "UTC-5:30",
		"-05:00": "UTC+5:00",
		"+14:00": "UTC-14:00",
		"-12:00": "UTC+12:00",
	} {
		if got, err := POSIXTimezone(in); err != nil || got != want {
			t.Errorf("POSIXTimezone(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"+14:01", "-12:01", "EST"} {
		if got, err := POSIXTimezone(in); err == nil {
			t.Errorf("POSIXTimezone(%q) = %q, want error", in, got)
		}
	}
}

func TestNamespaceAuthorized(t *testing.T) {
	cases := []struct {
		name    string
		server  string
		allowed []string
		user    string
		want    bool
		wantErr bool
	}{
		{"same namespace", "team-a", nil, "team-a", true, false},
		{"exact name", "team-a", []string{"team-b"}, "team-b", true, false},
		{"prefix glob", "team-a", []string{"team-*"}, "team-b", true, false},
		{"whole name, not substring", "team-a", []string{"team-*"}, "x-team-b", false, false},
		{"star matches all", "team-a", []string{"*"}, "anything", true, false},
		{"malformed glob denies", "team-a", []string{"Team-*"}, "team-b", false, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := NamespaceAuthorized(c.server, c.allowed, c.user)
			if (err != nil) != c.wantErr || got != c.want {
				t.Errorf("got (%v, %v), want (%v, err=%v)", got, err, c.want, c.wantErr)
			}
		})
	}
}
