package devserver

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "hamr.toml")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
	return path
}

func TestLoadConfig_Minimal(t *testing.T) {
	path := writeConfig(t, `
[[dev.watch]]
name = "go"
watch = "**/*.go"
cmd = "go build ./cmd/site"
`)

	cfg, err := LoadConfig(path)
	require.NoError(t, err)

	assert.Len(t, cfg.Dev.Watch, 1)
	assert.Equal(t, "go", cfg.Dev.Watch[0].Name)
	assert.Equal(t, StringOrSlice{"**/*.go"}, cfg.Dev.Watch[0].Watch)

	// No [proxy] section → proxy not configured, no defaults applied.
	assert.False(t, cfg.ProxyConfigured)
	assert.Equal(t, "", cfg.Proxy.Listen)
	assert.Equal(t, "", cfg.Proxy.Target)
	assert.Nil(t, cfg.Proxy.InjectReload)
	assert.Equal(t, 100*time.Millisecond, cfg.Dev.Watch[0].Debounce.Duration)
}

func TestLoadConfig_ProxyDefaults(t *testing.T) {
	path := writeConfig(t, `
[proxy]

[[dev.watch]]
name = "go"
watch = "**/*.go"
cmd = "go build ./cmd/site"
`)

	cfg, err := LoadConfig(path)
	require.NoError(t, err)

	// Empty [proxy] section → configured with defaults. Listen defaults to
	// loopback (localhost) — LAN exposure is an explicit opt-in.
	assert.True(t, cfg.ProxyConfigured)
	assert.Equal(t, "localhost:3000", cfg.Proxy.Listen)
	assert.Equal(t, ":8080", cfg.Proxy.Target)
	assert.True(t, *cfg.Proxy.InjectReload)
}

func TestLoadConfig_DevProxyAliases(t *testing.T) {
	path := writeConfig(t, `
[dev]
proxy_listen = ":4000"
proxy_target = ":9090"
inject_reload = false

[[dev.watch]]
name = "go"
watch = "**/*.go"
cmd = "go build ./cmd/site"
`)

	cfg, err := LoadConfig(path)
	require.NoError(t, err)

	assert.True(t, cfg.ProxyConfigured)
	assert.Equal(t, ":4000", cfg.Proxy.Listen)
	assert.Equal(t, ":9090", cfg.Proxy.Target)
	assert.False(t, *cfg.Proxy.InjectReload)
}

func TestLoadConfig_DevProxyTargetEnvRefFromDotenv(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".env"), []byte("PORT=8123\n"), 0o644))
	path := filepath.Join(dir, "hamr.toml")
	require.NoError(t, os.WriteFile(path, []byte(`
[dev]
proxy_listen = ":4000"
proxy_target = "$PORT"

[[dev.watch]]
name = "go"
watch = "**/*.go"
cmd = "go build ./cmd/site"
`), 0o644))

	cfg, err := LoadConfig(path)
	require.NoError(t, err)
	assert.Equal(t, ":8123", cfg.Proxy.Target)
}

func TestLoadConfig_ProxyTargetEnvRefMissing(t *testing.T) {
	path := writeConfig(t, `
[dev]
proxy_target = "$TARGET_ADDR"

[[dev.watch]]
name = "go"
watch = "**/*.go"
cmd = "go build ./cmd/site"
`)

	_, err := LoadConfig(path)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `proxy.target env ref "$TARGET_ADDR": not found`)
}

func TestLoadConfig_DevProxyAliasConflict(t *testing.T) {
	path := writeConfig(t, `
[proxy]
listen = ":3000"

[dev]
proxy_listen = ":4000"

[[dev.watch]]
name = "go"
watch = "**/*.go"
cmd = "go build ./cmd/site"
`)

	_, err := LoadConfig(path)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "proxy.listen and dev.proxy_listen both set with different values")
}

func TestLoadConfig_DevInjectReloadConflict(t *testing.T) {
	path := writeConfig(t, `
[proxy]
inject_reload = true

[dev]
inject_reload = false

[[dev.watch]]
name = "go"
watch = "**/*.go"
cmd = "go build ./cmd/site"
`)

	_, err := LoadConfig(path)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "proxy.inject_reload and dev.inject_reload both set with different values")
}

func TestLoadConfig_Full(t *testing.T) {
	path := writeConfig(t, `
[proxy]
listen = ":4000"
target = ":9090"
inject_reload = false

[[dev.watch]]
name = "templ"
watch = ["**/*.templ"]
ignore = ["*_templ.go"]
cmd = "templ generate"
debounce = 200
reload = "full"

[[dev.watch]]
name = "go"
watch = ["**/*.go"]
ignore = ["*_test.go"]
cmd = "go build -o ./tmp/app ./cmd/site"
run = "./tmp/app"
depends = ["templ"]
debounce = "300ms"
reload = true
env = ["PORT=8080"]
`)

	cfg, err := LoadConfig(path)
	require.NoError(t, err)

	assert.True(t, cfg.ProxyConfigured)
	assert.Equal(t, ":4000", cfg.Proxy.Listen)
	assert.Equal(t, ":9090", cfg.Proxy.Target)
	assert.False(t, *cfg.Proxy.InjectReload)

	require.Len(t, cfg.Dev.Watch, 2)

	templ := cfg.Dev.Watch[0]
	assert.Equal(t, "templ", templ.Name)
	assert.Equal(t, StringOrSlice{"**/*.templ"}, templ.Watch)
	assert.Equal(t, StringOrSlice{"*_templ.go"}, templ.Ignore)
	assert.Equal(t, 200*time.Millisecond, templ.Debounce.Duration)
	assert.Equal(t, ReloadFull, templ.Reload)

	goRule := cfg.Dev.Watch[1]
	assert.Equal(t, "go", goRule.Name)
	assert.Equal(t, StringOrSlice{"templ"}, goRule.Depends)
	assert.Equal(t, 300*time.Millisecond, goRule.Debounce.Duration)
	assert.Equal(t, ReloadFull, goRule.Reload)
	assert.Equal(t, []string{"PORT=8080"}, goRule.Env)
}

func TestLoadConfig_StringOrSlice(t *testing.T) {
	t.Run("string form", func(t *testing.T) {
		path := writeConfig(t, `
[[dev.watch]]
name = "test"
watch = "*.go"
cmd = "echo test"
`)
		cfg, err := LoadConfig(path)
		require.NoError(t, err)
		assert.Equal(t, StringOrSlice{"*.go"}, cfg.Dev.Watch[0].Watch)
	})

	t.Run("array form", func(t *testing.T) {
		path := writeConfig(t, `
[[dev.watch]]
name = "test"
watch = ["*.go", "*.templ"]
cmd = "echo test"
`)
		cfg, err := LoadConfig(path)
		require.NoError(t, err)
		assert.Equal(t, StringOrSlice{"*.go", "*.templ"}, cfg.Dev.Watch[0].Watch)
	})

	t.Run("empty array", func(t *testing.T) {
		path := writeConfig(t, `
[[dev.watch]]
name = "test"
watch = []
cmd = "echo test"
`)
		_, err := LoadConfig(path)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "at least one watch pattern")
	})
}

func TestLoadConfig_ReloadScope(t *testing.T) {
	tests := []struct {
		toml string
		want ReloadScope
	}{
		{`reload = true`, ReloadFull},
		{`reload = false`, ReloadNone},
		{`reload = "full"`, ReloadFull},
		{`reload = "css"`, ReloadCSS},
		{`reload = "none"`, ReloadNone},
		{`reload = "Full"`, ReloadFull},  // mixed case
		{`reload = "CSS"`, ReloadCSS},    // upper case
		{`reload = "true"`, ReloadFull},  // string "true"
		{`reload = "false"`, ReloadNone}, // string "false"
	}

	for _, tt := range tests {
		t.Run(tt.toml, func(t *testing.T) {
			path := writeConfig(t, `
[[dev.watch]]
name = "test"
watch = "*.go"
cmd = "echo test"
`+tt.toml+"\n")
			cfg, err := LoadConfig(path)
			require.NoError(t, err)
			assert.Equal(t, tt.want, cfg.Dev.Watch[0].Reload)
		})
	}
}

func TestLoadConfig_ReloadScope_Invalid(t *testing.T) {
	path := writeConfig(t, `
[[dev.watch]]
name = "test"
watch = "*.go"
cmd = "echo test"
reload = "invalid"
`)
	_, err := LoadConfig(path)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid reload scope")
}

func TestLoadConfig_Duration(t *testing.T) {
	t.Run("integer milliseconds", func(t *testing.T) {
		path := writeConfig(t, `
[[dev.watch]]
name = "test"
watch = "*.go"
cmd = "echo test"
debounce = 500
`)
		cfg, err := LoadConfig(path)
		require.NoError(t, err)
		assert.Equal(t, 500*time.Millisecond, cfg.Dev.Watch[0].Debounce.Duration)
	})

	t.Run("string duration", func(t *testing.T) {
		path := writeConfig(t, `
[[dev.watch]]
name = "test"
watch = "*.go"
cmd = "echo test"
debounce = "1s"
`)
		cfg, err := LoadConfig(path)
		require.NoError(t, err)
		assert.Equal(t, time.Second, cfg.Dev.Watch[0].Debounce.Duration)
	})

	t.Run("invalid string duration", func(t *testing.T) {
		path := writeConfig(t, `
[[dev.watch]]
name = "test"
watch = "*.go"
cmd = "echo test"
debounce = "not-a-duration"
`)
		_, err := LoadConfig(path)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid duration")
	})

	t.Run("zero defaults to 100ms", func(t *testing.T) {
		path := writeConfig(t, `
[[dev.watch]]
name = "test"
watch = "*.go"
cmd = "echo test"
`)
		cfg, err := LoadConfig(path)
		require.NoError(t, err)
		assert.Equal(t, 100*time.Millisecond, cfg.Dev.Watch[0].Debounce.Duration)
	})
}

func TestLoadConfig_DaemonOnly(t *testing.T) {
	path := writeConfig(t, `
[[dev.daemon]]
name = "tailwind"
cmd = "npx tailwindcss --watch"
env = ["NODE_ENV=development"]
`)
	cfg, err := LoadConfig(path)
	require.NoError(t, err)
	require.Len(t, cfg.Dev.Daemons, 1)
	assert.Equal(t, "tailwind", cfg.Dev.Daemons[0].Name)
	assert.Equal(t, "npx tailwindcss --watch", cfg.Dev.Daemons[0].Cmd)
	assert.Equal(t, []string{"NODE_ENV=development"}, cfg.Dev.Daemons[0].Env)
	assert.Empty(t, cfg.Dev.Watch)
}

func TestLoadConfig_DaemonsWithWatchRules(t *testing.T) {
	path := writeConfig(t, `
[[dev.daemon]]
name = "tailwind"
cmd = "npx tailwindcss --watch"

[[dev.watch]]
name = "go"
watch = "**/*.go"
cmd = "go build ./cmd/site"
`)
	cfg, err := LoadConfig(path)
	require.NoError(t, err)
	assert.Len(t, cfg.Dev.Daemons, 1)
	assert.Len(t, cfg.Dev.Watch, 1)
}

func TestLoadConfig_ValidationErrors(t *testing.T) {
	tests := []struct {
		name    string
		toml    string
		wantErr string
	}{
		{
			name:    "no watch rules or daemons",
			toml:    `[dev]`,
			wantErr: "no watch rules, daemons, or docker compose",
		},
		{
			name: "missing name",
			toml: `
[[dev.watch]]
watch = "*.go"
cmd = "echo"
`,
			wantErr: "name is required",
		},
		{
			name: "duplicate name",
			toml: `
[[dev.watch]]
name = "go"
watch = "*.go"
cmd = "echo"

[[dev.watch]]
name = "go"
watch = "*.go"
cmd = "echo"
`,
			wantErr: "duplicate name",
		},
		{
			name: "missing watch pattern",
			toml: `
[[dev.watch]]
name = "go"
cmd = "echo"
`,
			wantErr: "at least one watch pattern",
		},
		{
			name: "missing cmd and run",
			toml: `
[[dev.watch]]
name = "go"
watch = "*.go"
`,
			wantErr: "cmd or run is required",
		},
		{
			name: "unknown dependency",
			toml: `
[[dev.watch]]
name = "go"
watch = "*.go"
cmd = "echo"
depends = ["nonexistent"]
`,
			wantErr: "unknown dependency",
		},
		{
			name: "dependency cycle",
			toml: `
[[dev.watch]]
name = "a"
watch = "*.go"
cmd = "echo"
depends = ["b"]

[[dev.watch]]
name = "b"
watch = "*.go"
cmd = "echo"
depends = ["a"]
`,
			wantErr: "dependency cycle",
		},
		{
			name: "3-node dependency cycle",
			toml: `
[[dev.watch]]
name = "a"
watch = "*.go"
cmd = "echo"
depends = ["c"]

[[dev.watch]]
name = "b"
watch = "*.go"
cmd = "echo"
depends = ["a"]

[[dev.watch]]
name = "c"
watch = "*.go"
cmd = "echo"
depends = ["b"]
`,
			wantErr: "dependency cycle",
		},
		{
			name: "daemon missing name",
			toml: `
[[dev.daemon]]
cmd = "npx tailwindcss --watch"
`,
			wantErr: "name is required",
		},
		{
			name: "daemon missing cmd",
			toml: `
[[dev.daemon]]
name = "tailwind"
`,
			wantErr: "cmd is required",
		},
		{
			name: "duplicate daemon name",
			toml: `
[[dev.daemon]]
name = "tw"
cmd = "echo a"

[[dev.daemon]]
name = "tw"
cmd = "echo b"
`,
			wantErr: "duplicate daemon name",
		},
		{
			name: "daemon name collides with watch rule",
			toml: `
[[dev.daemon]]
name = "go"
cmd = "echo daemon"

[[dev.watch]]
name = "go"
watch = "*.go"
cmd = "echo watch"
`,
			wantErr: "duplicate name",
		},
		{
			name: "negative log file max lines",
			toml: `
[dev]
log_file_max_lines = -1

[[dev.watch]]
name = "go"
watch = "*.go"
cmd = "echo"
`,
			wantErr: "log_file_max_lines must be greater than 0",
		},
		{
			name: "invalid proxy listen port",
			toml: `
[proxy]
listen = "noport"

[[dev.watch]]
name = "go"
watch = "*.go"
cmd = "echo"
`,
			wantErr: "proxy.listen",
		},
		{
			name: "invalid proxy target port",
			toml: `
[proxy]
target = ":99999"

[[dev.watch]]
name = "go"
watch = "*.go"
cmd = "echo"
`,
			wantErr: "proxy.target",
		},
		{
			name: "invalid dev proxy listen port",
			toml: `
[dev]
proxy_listen = "noport"

[[dev.watch]]
name = "go"
watch = "*.go"
cmd = "echo"
`,
			wantErr: "proxy.listen",
		},
		{
			name: "invalid dev proxy target port",
			toml: `
[dev]
proxy_target = ":99999"

[[dev.watch]]
name = "go"
watch = "*.go"
cmd = "echo"
`,
			wantErr: "proxy.target",
		},
		{
			name: "invalid dev proxy target env value",
			toml: `
[dev]
proxy_target = "$TARGET_ADDR"

[[dev.watch]]
name = "go"
watch = "*.go"
cmd = "echo"
`,
			wantErr: `proxy.target env ref "$TARGET_ADDR": not found`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeConfig(t, tt.toml)
			_, err := LoadConfig(path)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestLoadConfig_FileNotFound(t *testing.T) {
	_, err := LoadConfig("/nonexistent/hamr.toml")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "read config")
}

func TestLoadConfig_MalformedTOML(t *testing.T) {
	path := writeConfig(t, `this is not valid toml {{{`)
	_, err := LoadConfig(path)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "parse config")
}

func TestValidateAddr(t *testing.T) {
	tests := []struct {
		addr    string
		wantErr bool
	}{
		{":8080", false},
		{":0", false},
		{":65535", false},
		{"localhost:3000", false},
		{"[::1]:3000", false}, // IPv6 loopback — net.Listen accepts it
		{"[::]:8080", false},  // IPv6 any
		{"noport", true},
		{":99999", true},
		{":abc", true},
		{":-1", true},
	}

	for _, tt := range tests {
		t.Run(tt.addr, func(t *testing.T) {
			err := validateAddr(tt.addr)
			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestDetectCycles(t *testing.T) {
	t.Run("no cycle", func(t *testing.T) {
		err := detectCycles([]WatchRule{
			{Name: "a"},
			{Name: "b", Depends: StringOrSlice{"a"}},
			{Name: "c", Depends: StringOrSlice{"b"}},
		})
		assert.NoError(t, err)
	})

	t.Run("self cycle", func(t *testing.T) {
		err := detectCycles([]WatchRule{
			{Name: "a", Depends: StringOrSlice{"a"}},
		})
		assert.Error(t, err)
	})

	t.Run("diamond no cycle", func(t *testing.T) {
		err := detectCycles([]WatchRule{
			{Name: "a"},
			{Name: "b", Depends: StringOrSlice{"a"}},
			{Name: "c", Depends: StringOrSlice{"a"}},
			{Name: "d", Depends: StringOrSlice{"b", "c"}},
		})
		assert.NoError(t, err)
	})
}

func TestLoadConfig_DockerCompose(t *testing.T) {
	path := writeConfig(t, `
[[dev.docker_compose]]
name = "infra"
file = "docker-compose.yml"
services = ["postgres", "redis"]
keep_running = true
env = ["COMPOSE_PROJECT_NAME=myapp"]

[[dev.watch]]
name = "go"
watch = "**/*.go"
cmd = "go build ./cmd/site"
`)
	cfg, err := LoadConfig(path)
	require.NoError(t, err)
	require.Len(t, cfg.Dev.DockerCompose, 1)
	dc := cfg.Dev.DockerCompose[0]
	assert.Equal(t, "infra", dc.Name)
	assert.Equal(t, "docker-compose.yml", dc.File)
	assert.Equal(t, []string{"postgres", "redis"}, dc.Services)
	assert.True(t, dc.KeepRunning)
	assert.Equal(t, []string{"COMPOSE_PROJECT_NAME=myapp"}, dc.Env)
}

func TestLoadConfig_DockerComposeOnly(t *testing.T) {
	path := writeConfig(t, `
[[dev.docker_compose]]
name = "infra"
file = "docker-compose.yml"
`)
	cfg, err := LoadConfig(path)
	require.NoError(t, err)
	require.Len(t, cfg.Dev.DockerCompose, 1)
	assert.Empty(t, cfg.Dev.Watch)
	assert.Empty(t, cfg.Dev.Daemons)
}

func TestLoadConfig_DockerCompose_ValidationErrors(t *testing.T) {
	tests := []struct {
		name    string
		toml    string
		wantErr string
	}{
		{
			name: "missing name",
			toml: `
[[dev.docker_compose]]
file = "docker-compose.yml"
`,
			wantErr: "name is required",
		},
		{
			name: "missing file",
			toml: `
[[dev.docker_compose]]
name = "infra"
`,
			wantErr: "file is required",
		},
		{
			name: "duplicate docker compose name",
			toml: `
[[dev.docker_compose]]
name = "infra"
file = "docker-compose.yml"

[[dev.docker_compose]]
name = "infra"
file = "docker-compose.dev.yml"
`,
			wantErr: "duplicate name",
		},
		{
			name: "docker compose name collides with daemon",
			toml: `
[[dev.docker_compose]]
name = "bg"
file = "docker-compose.yml"

[[dev.daemon]]
name = "bg"
cmd = "echo daemon"
`,
			wantErr: "duplicate",
		},
		{
			name: "docker compose name collides with watch rule",
			toml: `
[[dev.docker_compose]]
name = "go"
file = "docker-compose.yml"

[[dev.watch]]
name = "go"
watch = "*.go"
cmd = "echo"
`,
			wantErr: "duplicate name",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeConfig(t, tt.toml)
			_, err := LoadConfig(path)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestLoadConfig_RunOnly(t *testing.T) {
	path := writeConfig(t, `
[[dev.watch]]
name = "server"
watch = "**/*.go"
run = "./tmp/app"
`)
	cfg, err := LoadConfig(path)
	require.NoError(t, err)
	assert.Equal(t, "", cfg.Dev.Watch[0].Cmd)
	assert.Equal(t, "./tmp/app", cfg.Dev.Watch[0].Run)
}

func TestLoadConfig_StripeDisabledByDefault(t *testing.T) {
	path := writeConfig(t, `
[[dev.watch]]
name = "go"
watch = "*.go"
cmd = "echo"
`)
	cfg, err := LoadConfig(path)
	require.NoError(t, err)
	assert.False(t, cfg.Dev.Stripe.Active())
	assert.Equal(t, StripeModeOff, cfg.Dev.Stripe.ResolvedMode())
}

func TestLoadConfig_StripeEnabled(t *testing.T) {
	path := writeConfig(t, `
[proxy]
listen = ":3000"
target = ":8080"

[dev.stripe]
mode = "mock"
listen_latest = true
webhook_url = "http://localhost:8080/api/webhooks/stripe"
webhook_secret = "whsec_dev_local"

[[dev.watch]]
name = "go"
watch = "*.go"
cmd = "echo"
`)
	cfg, err := LoadConfig(path)
	require.NoError(t, err)
	assert.Equal(t, StripeModeMock, cfg.Dev.Stripe.ResolvedMode())
	assert.True(t, cfg.Dev.Stripe.ListenLatest)
	assert.Len(t, cfg.Dev.Stripe.ResolvedThinEvents(), 2)
	assert.Equal(t, "http://localhost:8080/api/webhooks/stripe", cfg.Dev.Stripe.WebhookURL)
	assert.Equal(t, "whsec_dev_local", cfg.Dev.Stripe.WebhookSecret)
}

func TestLoadConfig_StripeValidation(t *testing.T) {
	tests := []struct {
		name    string
		toml    string
		wantErr string
	}{
		{
			name: "mock without webhook_url",
			toml: `
[dev.stripe]
mode = "mock"
webhook_secret = "whsec_x"

[[dev.watch]]
name = "go"
watch = "*.go"
cmd = "echo"
`,
			wantErr: "dev.stripe.webhook_url is required",
		},
		{
			name: "listen without webhook_secret",
			toml: `
[dev.stripe]
mode = "listen"
webhook_url = "http://localhost:8080/wh"

[[dev.watch]]
name = "go"
watch = "*.go"
cmd = "echo"
`,
			wantErr: "dev.stripe.webhook_secret is required",
		},
		{
			name: "unknown mode",
			toml: `
[dev.stripe]
mode = "on"

[[dev.watch]]
name = "go"
watch = "*.go"
cmd = "echo"
`,
			wantErr: `dev.stripe.mode "on"`,
		},
		{
			name: "enabled was replaced by mode",
			toml: `
[dev.stripe]
enabled = true
webhook_url = "http://localhost:8080/wh"
webhook_secret = "whsec_x"

[[dev.watch]]
name = "go"
watch = "*.go"
cmd = "echo"
`,
			wantErr: `dev.stripe.enabled was replaced by mode: use mode = "mock" (or "off")`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeConfig(t, tt.toml)
			_, err := LoadConfig(path)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestLoadConfig_RandomPortAllowedWhenMockEnabled(t *testing.T) {
	// The runner now derives HAMR_DEV_URL / HAMR_STRIPE_MOCK_URL after the
	// proxy listener has actually bound, so :0/random-bind is legal even
	// when mail/stripe mocks are enabled.
	tests := []struct {
		name string
		toml string
	}{
		{
			name: "email mock + :0",
			toml: `
[proxy]
listen = ":0"
target = ":8080"

[dev.email]
enabled = true

[[dev.watch]]
name = "go"
watch = "*.go"
cmd = "echo"
`,
		},
		{
			name: "stripe mock + :0",
			toml: `
[proxy]
listen = ":0"
target = ":8080"

[dev.stripe]
mode = "mock"
webhook_url = "http://localhost:8080/wh"
webhook_secret = "whsec_x"

[[dev.watch]]
name = "go"
watch = "*.go"
cmd = "echo"
`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeConfig(t, tt.toml)
			_, err := LoadConfig(path)
			require.NoError(t, err)
		})
	}
}

func TestLoadConfig_RandomPortOKWhenMocksDisabled(t *testing.T) {
	// No mocks → no URL derivation → ":0" is fine. Covers deliberate
	// dev-server-only smoke test patterns.
	tomlStr := `
[proxy]
listen = ":0"
target = ":8080"

[[dev.watch]]
name = "go"
watch = "*.go"
cmd = "echo"
`
	path := writeConfig(t, tomlStr)
	_, err := LoadConfig(path)
	require.NoError(t, err)
}

func TestValidateRuleDir(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "frontend"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "notadir"), []byte("x"), 0o644))
	outside := t.TempDir()
	require.NoError(t, os.Symlink(outside, filepath.Join(root, "escape")))

	tests := []struct {
		name    string
		dir     string
		wantErr string
	}{
		{name: "empty means project root", dir: ""},
		{name: "existing subdir", dir: "frontend"},
		{name: "missing", dir: "frontned", wantErr: "does not exist"},
		{name: "file not dir", dir: "notadir", wantErr: "not a directory"},
		{name: "absolute", dir: outside, wantErr: "must be relative"},
		{name: "parent escape", dir: "../elsewhere", wantErr: "does not exist"},
		{name: "symlink escape", dir: "escape", wantErr: "outside the project root"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateRuleDir(root, tt.dir)
			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

// writePrefs drops a .pref.hamr.toml next to an already-written config.
func writePrefs(t *testing.T, configPath, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(PrefsPathFor(configPath), []byte(content), 0o644))
}

func TestLoadConfig_PrefsOverrideMergesPerKey(t *testing.T) {
	path := writeConfig(t, `
[proxy]
listen = ":8080"
target = "localhost:3000"

[[dev.watch]]
name = "go"
watch = "**/*.go"
cmd = "go build ./cmd/site"
`)
	// Only the one key the developer cares about — everything else in the
	// team config must survive.
	writePrefs(t, path, `
[proxy]
listen = ":9999"
`)

	cfg, err := LoadConfig(path)
	require.NoError(t, err)

	assert.Equal(t, ":9999", cfg.Proxy.Listen)
	assert.Equal(t, "localhost:3000", cfg.Proxy.Target)
	require.Len(t, cfg.Dev.Watch, 1)
	assert.Equal(t, "go", cfg.Dev.Watch[0].Name)
}

func TestLoadConfig_PrefsOverrideAloneConfiguresProxy(t *testing.T) {
	path := writeConfig(t, `
[[dev.watch]]
name = "go"
watch = "**/*.go"
cmd = "go build ./cmd/site"
`)
	writePrefs(t, path, `
[proxy]
listen = ":8080"
target = "localhost:3000"
`)

	cfg, err := LoadConfig(path)
	require.NoError(t, err)

	// The base file has no proxy keys at all — the flag must come from the
	// override, or defaults never get applied and the proxy never starts.
	assert.True(t, cfg.ProxyConfigured)
	assert.Equal(t, ":8080", cfg.Proxy.Listen)
}

func TestLoadConfig_PrefsOverrideReplacesWholeWatchList(t *testing.T) {
	path := writeConfig(t, `
[[dev.watch]]
name = "go"
watch = "**/*.go"
cmd = "go build ./cmd/site"

[[dev.watch]]
name = "templ"
watch = "**/*.templ"
cmd = "templ generate"
`)
	writePrefs(t, path, `
[[dev.watch]]
name = "go"
watch = "**/*.go"
cmd = "go build -race ./cmd/site"
`)

	cfg, err := LoadConfig(path)
	require.NoError(t, err)

	// Documented sharp edge: arrays of tables replace, they don't merge.
	require.Len(t, cfg.Dev.Watch, 1)
	assert.Equal(t, "go build -race ./cmd/site", cfg.Dev.Watch[0].Cmd)
}

func TestLoadConfig_PrefsOverrideInvalidTOMLErrors(t *testing.T) {
	path := writeConfig(t, `
[[dev.watch]]
name = "go"
watch = "**/*.go"
cmd = "go build ./cmd/site"
`)
	writePrefs(t, path, "[proxy\nlisten = \":9999\"\n")

	_, err := LoadConfig(path)
	require.Error(t, err)
	assert.Contains(t, err.Error(), PrefsFileName)
}

func TestLoadConfig_PrefsOverrideUsingProxyAliasConflicts(t *testing.T) {
	// The base file spells it [proxy].listen; the override spells it
	// [dev].proxy_listen. Both land in the merged struct with different
	// values, which applyProxyAliases treats as a conflict.
	path := writeConfig(t, `
[proxy]
listen = ":8080"
target = "localhost:3000"

[[dev.watch]]
name = "go"
watch = "**/*.go"
cmd = "go build ./cmd/site"
`)
	writePrefs(t, path, `
[dev]
proxy_listen = ":9999"
`)

	_, err := LoadConfig(path)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "proxy.listen and dev.proxy_listen")
}

func TestLoadConfig_NoPrefsIgnoresOverride(t *testing.T) {
	path := writeConfig(t, `
[proxy]
listen = ":8080"
target = "localhost:3000"

[[dev.watch]]
name = "go"
watch = "**/*.go"
cmd = "go build ./cmd/site"
`)
	writePrefs(t, path, `
[proxy]
listen = ":9999"
`)

	cfg, err := LoadConfigNoPrefs(path)
	require.NoError(t, err)
	assert.Equal(t, ":8080", cfg.Proxy.Listen)
}
