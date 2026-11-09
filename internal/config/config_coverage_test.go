package config

import (
	"bytes"
	"encoding/base64"
	"log/slog"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"
)

var goodKey = base64.StdEncoding.EncodeToString(make([]byte, 32))

// clean removes every TILDOC_ variable for the test and sets the required ones.
func clean(t *testing.T) {
	t.Helper()
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, "TILDOC_") {
			t.Setenv(k, "")
			os.Unsetenv(k)
		}
	}
	t.Setenv("TILDOC_DATABASE_URL", "postgres://x")
	t.Setenv("TILDOC_MASTER_KEY", goodKey)
}

func TestDefaultsAreSafe(t *testing.T) {
	clean(t)
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !c.CookieSecure {
		t.Error("cookies must be secure unless turned off")
	}
	if len(c.TrustedProxies) != 0 {
		t.Error("no proxy may be trusted by default")
	}
	if c.OfficeURL != "" || c.GoogleClientID != "" {
		t.Error("office and Google login must be off by default")
	}
	if c.TrashRetention != 30*24*time.Hour || c.SessionTTL != 30*24*time.Hour || c.MaxUploadBytes != 50<<30 {
		t.Errorf("defaults changed: %+v", c)
	}
	if c.BackupDir != "./data/backups" {
		t.Errorf("backup dir %q", c.BackupDir)
	}
	if c.LogLevel != slog.LevelInfo {
		t.Errorf("log level %v", c.LogLevel)
	}
}

func TestRequiredSettings(t *testing.T) {
	clean(t)
	os.Unsetenv("TILDOC_DATABASE_URL")
	os.Unsetenv("TILDOC_MASTER_KEY")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "TILDOC_DATABASE_URL") || !strings.Contains(err.Error(), "TILDOC_MASTER_KEY") {
		t.Fatalf("both settings must be reported: %v", err)
	}
}

func TestMasterKey(t *testing.T) {
	enc := base64.StdEncoding.EncodeToString
	for name, tc := range map[string]struct {
		key string
		ok  bool
	}{
		"32 bytes":     {enc(make([]byte, 32)), true},
		"31 bytes":     {enc(make([]byte, 31)), false},
		"33 bytes":     {enc(make([]byte, 33)), false},
		"not base64":   {"not*base64", false},
		"blank":        {"   ", false},
		"url encoding": {base64.URLEncoding.EncodeToString(bytes.Repeat([]byte{0xff}, 32)), false},
	} {
		t.Run(name, func(t *testing.T) {
			clean(t)
			t.Setenv("TILDOC_MASTER_KEY", tc.key)
			c, err := Load()
			if (err == nil) != tc.ok {
				t.Fatalf("err = %v, want ok = %v", err, tc.ok)
			}
			if tc.ok && len(c.MasterKey) != 32 {
				t.Fatalf("key length %d", len(c.MasterKey))
			}
		})
	}
}

func TestValueParsing(t *testing.T) {
	for _, tc := range []struct {
		name, key, val string
		bad            bool
		check          func(*Config) bool
	}{
		{name: "days", key: "TILDOC_TRASH_RETENTION", val: "7d", check: func(c *Config) bool { return c.TrashRetention == 7*24*time.Hour }},
		{name: "go duration", key: "TILDOC_SESSION_TTL", val: "90m", check: func(c *Config) bool { return c.SessionTTL == 90*time.Minute }},
		{name: "bad days", key: "TILDOC_TRASH_RETENTION", val: "xd", bad: true},
		{name: "bare number", key: "TILDOC_SESSION_TTL", val: "90", bad: true},
		{name: "cookie off", key: "TILDOC_COOKIE_SECURE", val: "false", check: func(c *Config) bool { return !c.CookieSecure }},
		{name: "bad bool", key: "TILDOC_COOKIE_SECURE", val: "maybe", bad: true},
		{name: "bad int", key: "TILDOC_MAX_UPLOAD_BYTES", val: "1GB", bad: true},
		{name: "int", key: "TILDOC_MAX_UPLOAD_BYTES", val: "1024", check: func(c *Config) bool { return c.MaxUploadBytes == 1024 }},
		{name: "workers floor", key: "TILDOC_WORKER_CONCURRENCY", val: "0", check: func(c *Config) bool { return c.WorkerConcurrency == 1 }},
		{name: "spaces trimmed", key: "TILDOC_S3_REGION", val: "  eu-1\t", check: func(c *Config) bool { return c.S3Region == "eu-1" }},
		{name: "public url slash", key: "TILDOC_PUBLIC_URL", val: "https://a.example/", check: func(c *Config) bool { return c.PublicURL == "https://a.example" }},
		{name: "log upper case", key: "TILDOC_LOG_LEVEL", val: "DEBUG", check: func(c *Config) bool { return c.LogLevel == slog.LevelDebug }},
		{name: "log unknown", key: "TILDOC_LOG_LEVEL", val: "loud", check: func(c *Config) bool { return c.LogLevel == slog.LevelInfo }},
		{name: "backup dir", key: "TILDOC_BACKUP_DIR", val: "/b", check: func(c *Config) bool { return c.BackupDir == "/b" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clean(t)
			t.Setenv(tc.key, tc.val)
			c, err := Load()
			if tc.bad {
				if err == nil || !strings.Contains(err.Error(), tc.key) {
					t.Fatalf("want an error naming %s, got %v", tc.key, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !tc.check(c) {
				t.Fatalf("value not applied: %+v", c)
			}
		})
	}
}

func TestTrustedProxies(t *testing.T) {
	clean(t)
	t.Setenv("TILDOC_TRUSTED_PROXIES", " 10.0.0.0/8, 192.0.2.1 ,,::1")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	want := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("192.0.2.1/32"), netip.MustParsePrefix("::1/128")}
	if len(c.TrustedProxies) != len(want) {
		t.Fatalf("%v", c.TrustedProxies)
	}
	for i := range want {
		if c.TrustedProxies[i] != want[i] {
			t.Errorf("%d: %v, want %v", i, c.TrustedProxies[i], want[i])
		}
	}
	for _, bad := range []string{"10.0.0.0/33", "example.org", "10.0.0.0/8,nope"} {
		clean(t)
		t.Setenv("TILDOC_TRUSTED_PROXIES", bad)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "TILDOC_TRUSTED_PROXIES") {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

func TestOfficeSettings(t *testing.T) {
	const pub, office, wopi = "https://docs.example", "https://office.example", "https://docs.example"
	for _, tc := range []struct {
		name                      string
		office, internal, wopiURL string
		wantErr                   string
	}{
		{name: "valid", office: office, wopiURL: wopi},
		{name: "same origin", office: pub, wopiURL: wopi, wantErr: "different origin"},
		{name: "same origin other case", office: "HTTPS://DOCS.example", wopiURL: wopi, wantErr: "different origin"},
		{name: "same origin with slash", office: pub + "/", wopiURL: wopi, wantErr: "different origin"},
		{name: "other port is another origin", office: pub + ":8443", wopiURL: wopi},
		{name: "path", office: office + "/lool", wopiURL: wopi, wantErr: "TILDOC_OFFICE_URL"},
		{name: "query", office: office + "?a=1", wopiURL: wopi, wantErr: "TILDOC_OFFICE_URL"},
		{name: "scheme", office: "ftp://office.example", wopiURL: wopi, wantErr: "TILDOC_OFFICE_URL"},
		{name: "no host", office: "https://", wopiURL: wopi, wantErr: "TILDOC_OFFICE_URL"},
		{name: "wopi required", office: office, wantErr: "TILDOC_WOPI_URL"},
		{name: "bad wopi", office: office, wopiURL: "nonsense", wantErr: "TILDOC_WOPI_URL"},
		{name: "bad internal", office: office, internal: "ftp://x", wopiURL: wopi, wantErr: "TILDOC_OFFICE_INTERNAL_URL"},
		{name: "off ignores the rest", wopiURL: "nonsense"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clean(t)
			t.Setenv("TILDOC_PUBLIC_URL", pub)
			t.Setenv("TILDOC_OFFICE_URL", tc.office)
			if tc.internal != "" {
				t.Setenv("TILDOC_OFFICE_INTERNAL_URL", tc.internal)
			}
			t.Setenv("TILDOC_WOPI_URL", tc.wopiURL)
			c, err := Load()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				if tc.office != "" && c.OfficeInternalURL != c.OfficeURL {
					t.Fatalf("internal url should default to the office url: %q", c.OfficeInternalURL)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("want %q, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestOfficeOriginDefaultPort(t *testing.T) {
	clean(t)
	t.Setenv("TILDOC_PUBLIC_URL", "https://docs.example")
	t.Setenv("TILDOC_OFFICE_URL", "https://docs.example:443")
	t.Setenv("TILDOC_WOPI_URL", "https://docs.example")
	if _, err := Load(); err == nil {
		t.Fatal("same origin accepted through the default port")
	}
}

func TestGoogleCredentialsBelongTogether(t *testing.T) {
	for _, tc := range [][2]string{{"id", ""}, {"", "secret"}} {
		clean(t)
		t.Setenv("TILDOC_GOOGLE_CLIENT_ID", tc[0])
		t.Setenv("TILDOC_GOOGLE_CLIENT_SECRET", tc[1])
		if _, err := Load(); err == nil {
			t.Errorf("%v accepted", tc)
		}
	}
	clean(t)
	t.Setenv("TILDOC_GOOGLE_CLIENT_ID", "id")
	t.Setenv("TILDOC_GOOGLE_CLIENT_SECRET", "secret")
	if _, err := Load(); err != nil {
		t.Fatal(err)
	}
}

func TestLoadReportsEveryProblem(t *testing.T) {
	clean(t)
	t.Setenv("TILDOC_SESSION_TTL", "x")
	t.Setenv("TILDOC_COOKIE_SECURE", "x")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "TILDOC_SESSION_TTL") || !strings.Contains(err.Error(), "TILDOC_COOKIE_SECURE") {
		t.Fatalf("%v", err)
	}
}
