package cmd

import (
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"
	"github.com/FyrmForge/hamr/internal/devserver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const setupBaseTOML = `[hamr]
version = "0.24.0"

[static]
dir = "frontend/static"

[dev]
log_file = ".hamr/dev_logs.txt"

[[dev.watch]]
name = "site"
watch = "**/*.go"
cmd = "go build ./..."

[lint.templ]
img-alt = "warning"
`

func writeSetupProject(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "hamr.toml"), []byte(content), 0o644))
	return dir
}

func TestWriteMCPConfig_InsertsBlocksAndKeepsRest(t *testing.T) {
	dir := writeSetupProject(t, setupBaseTOML)
	path := filepath.Join(dir, "hamr.toml")

	access := map[string]string{"dev": "read", "logs": "read", "build": "write", "stripe": "deny"}
	changed, err := writeMCPConfig(path, true, access, false)
	require.NoError(t, err)
	assert.True(t, changed)

	// The rest of the file survives untouched.
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(data), `dir = "frontend/static"`)
	assert.Contains(t, string(data), `img-alt = "warning"`)

	// And the result is a config the dev server accepts, with the levels set.
	cfg, err := devserver.LoadConfig(path)
	require.NoError(t, err)
	assert.True(t, cfg.Dev.MCP.Enabled)
	assert.Equal(t, access, cfg.Dev.MCP.Access)
}

func TestWriteMCPConfig_RewritesExistingBlocks(t *testing.T) {
	dir := writeSetupProject(t, setupBaseTOML+`
[dev.mcp]
enabled = true

[dev.mcp.access]
dev = "read"
docker = "write"
`)
	path := filepath.Join(dir, "hamr.toml")

	changed, err := writeMCPConfig(path, false, map[string]string{"dev": "read"}, false)
	require.NoError(t, err)
	assert.True(t, changed)

	cfg, err := devserver.LoadConfig(path)
	require.NoError(t, err)
	assert.False(t, cfg.Dev.MCP.Enabled)
	assert.Equal(t, map[string]string{"dev": "read"}, cfg.Dev.MCP.Access,
		"stale areas from the previous block must not survive")
}

func TestWriteMCPConfig_NoChangeAndDryRun(t *testing.T) {
	access := map[string]string{"dev": "read"}

	dir := writeSetupProject(t, setupBaseTOML)
	path := filepath.Join(dir, "hamr.toml")
	_, err := writeMCPConfig(path, true, access, false)
	require.NoError(t, err)

	changed, err := writeMCPConfig(path, true, access, false)
	require.NoError(t, err)
	assert.False(t, changed, "writing the same values twice is a no-op")

	// Dry run reports the change without touching the file.
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	changed, err = writeMCPConfig(path, false, access, true)
	require.NoError(t, err)
	assert.True(t, changed)
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, string(before), string(after))
}

func TestCollectAccess_ReadsFormBindings(t *testing.T) {
	c := &setupChoices{Access: map[string]string{}}
	for _, area := range devserver.MCPAreaNames() {
		c.Access[area] = "deny"
	}

	accessSelects(c) // builds the bindings the pickers write through
	*c.accessPtrs["docker"] = "write"
	c.collectAccess()

	assert.Equal(t, "write", c.Access["docker"])
	assert.Equal(t, "deny", c.Access["mail"])
}

func TestApplySetup_WritesConfigAndAgentFiles(t *testing.T) {
	dir := writeSetupProject(t, setupBaseTOML)

	c := &setupChoices{
		Agents:  []string{"claude"},
		Enabled: true,
		Access:  map[string]string{"dev": "read", "build": "write"},
	}
	require.NoError(t, applySetup(dir, c, false))

	cfg, err := devserver.LoadConfig(filepath.Join(dir, "hamr.toml"))
	require.NoError(t, err)
	assert.True(t, cfg.Dev.MCP.Enabled)
	assert.Equal(t, "write", cfg.Dev.MCP.Access["build"])

	mcpJSON, err := os.ReadFile(filepath.Join(dir, ".mcp.json"))
	require.NoError(t, err)
	assert.Contains(t, string(mcpJSON), "hamr-dev")

	// Unselected agents are left alone.
	_, err = os.Stat(filepath.Join(dir, "opencode.json"))
	assert.True(t, os.IsNotExist(err))
}

func TestApplySetup_DryRunWritesNothing(t *testing.T) {
	dir := writeSetupProject(t, setupBaseTOML)

	c := &setupChoices{Agents: []string{"claude"}, Enabled: true, Access: map[string]string{"dev": "read"}}
	require.NoError(t, applySetup(dir, c, true))

	data, err := os.ReadFile(filepath.Join(dir, "hamr.toml"))
	require.NoError(t, err)
	assert.Equal(t, setupBaseTOML, string(data))
	_, err = os.Stat(filepath.Join(dir, ".mcp.json"))
	assert.True(t, os.IsNotExist(err))
}

const agentsDoc = `# myapp — Project Conventions

## Build & Test

make test

## CSS

Tailwind.
`

func TestBuildAgentMCPSection_ScopedToGrantedAreas(t *testing.T) {
	section := buildAgentMCPSection(true, map[string]string{
		"logs": "read", "build": "write", "mail": "read", "stripe": "deny",
	})

	assert.Contains(t, section, "logs.read")
	assert.Contains(t, section, "rebuild.all", "build is write, so the rebuild habit applies")
	assert.Contains(t, section, "mail.get")
	assert.NotContains(t, section, "mail.clear", "mail is read-only here")
	assert.NotContains(t, section, "stripe", "denied areas produce no instructions")

	assert.Empty(t, buildAgentMCPSection(false, map[string]string{"logs": "read"}),
		"gateway off means no instructions")
	assert.Empty(t, buildAgentMCPSection(true, map[string]string{"logs": "deny"}),
		"nothing granted means no instructions")
}

func TestUpsertMarkdownSection(t *testing.T) {
	body := "## hamr MCP\n\nUse the tools.\n"

	added := upsertMarkdownSection(agentsDoc, "hamr MCP", body)
	assert.Contains(t, added, "Use the tools.")
	assert.Contains(t, added, "## CSS", "other sections survive")

	assert.Equal(t, added, upsertMarkdownSection(added, "hamr MCP", body),
		"re-upserting identical content is a no-op")

	replaced := upsertMarkdownSection(added, "hamr MCP", "## hamr MCP\n\nDifferent.\n")
	assert.Contains(t, replaced, "Different.")
	assert.NotContains(t, replaced, "Use the tools.")

	removed := upsertMarkdownSection(added, "hamr MCP", "")
	assert.NotContains(t, removed, "hamr MCP")
	assert.Contains(t, removed, "## CSS")
	assert.Equal(t, removed, upsertMarkdownSection(removed, "hamr MCP", ""))
}

func TestUpsertMarkdownSection_MidDocumentSectionKeepsNeighbours(t *testing.T) {
	doc := "# Title\n\n## hamr MCP\n\nold\n\n## Next\n\nkeep me\n"

	out := upsertMarkdownSection(doc, "hamr MCP", "## hamr MCP\n\nnew\n")
	assert.Contains(t, out, "new")
	assert.NotContains(t, out, "old")
	assert.Contains(t, out, "## Next\n\nkeep me")
}

func TestApplySetup_WritesAgentInstructionFiles(t *testing.T) {
	dir := writeSetupProject(t, setupBaseTOML)
	for _, f := range agentInstructionFiles {
		require.NoError(t, os.WriteFile(filepath.Join(dir, f), []byte(agentsDoc), 0o644))
	}

	c := &setupChoices{Enabled: true, Access: map[string]string{"logs": "read", "build": "write"}}
	require.NoError(t, applySetup(dir, c, false))

	for _, f := range agentInstructionFiles {
		data, err := os.ReadFile(filepath.Join(dir, f))
		require.NoError(t, err)
		assert.Contains(t, string(data), "## hamr MCP", f)
		assert.Contains(t, string(data), "console.read", f)
		assert.Contains(t, string(data), "## CSS", f)
	}

	// Turning the gateway off removes the section again.
	off := &setupChoices{Enabled: false, Access: map[string]string{"logs": "read"}}
	require.NoError(t, applySetup(dir, off, false))
	data, err := os.ReadFile(filepath.Join(dir, "AGENTS.md"))
	require.NoError(t, err)
	assert.NotContains(t, string(data), "hamr MCP")
}

func TestWriteAgentMCPSection_SkipsMissingFile(t *testing.T) {
	dir := t.TempDir()
	changed, err := writeAgentMCPSection(filepath.Join(dir, "AGENTS.md"), true,
		map[string]string{"logs": "read"}, false)
	require.NoError(t, err)
	assert.False(t, changed)
}

// Drives the first form group headlessly — huh reads scripted keystrokes and
// renders into a discard writer — so the form itself is exercised without a TTY.
// Keys: toggle the first agent, tab to the confirm and accept it, then Enter
// through the remaining groups until the form completes. Input is gated on what
// the form has rendered, never on timing, so the run is deterministic.
func TestSetupForm_DrivenHeadlessly(t *testing.T) {
	c := &setupChoices{Access: map[string]string{}}
	for _, area := range devserver.MCPAreaNames() {
		c.Access[area] = "deny"
	}

	// Input is gated on the rendered output: group one's keys go in only once
	// its title is on screen, and the Enters that accept the remaining groups
	// only once group two is showing. Nothing is sent to a form that has not
	// started reading, so no keypress can be swallowed.
	out := &syncBuf{}
	in, w := io.Pipe()
	defer func() { _ = w.Close() }()
	form := newSetupForm(t.TempDir(), c)
	form.SubmitCmd = tea.Quit
	form.CancelCmd = tea.Interrupt
	prog := tea.NewProgram(viewRecorder{form: form, out: out},
		tea.WithInput(in), tea.WithOutput(io.Discard), tea.WithWindowSize(100, 40))

	done := make(chan error, 1)
	go func() { _, err := prog.Run(); done <- err }()

	waitFor := func(text string) {
		t.Helper()
		require.Eventually(t, func() bool { return out.contains(text) },
			30*time.Second, 5*time.Millisecond, "form never rendered %q; last view: %q", text, out.get())
	}
	waitFor("MCP bridge")
	_, err := io.WriteString(w, "x\r\ty\r")
	require.NoError(t, err)
	waitFor("Tool permissions")

	// Enters on the later groups just accept defaults until Run returns; the
	// loop stops as soon as it does, so the count is not load-bearing.
	for {
		select {
		case err := <-done:
			require.NoError(t, err)
			assert.Equal(t, []string{"claude"}, c.Agents, "x toggled the first agent")
			assert.True(t, c.Enabled, "y accepted the gateway confirm")
			return
		case <-time.After(20 * time.Millisecond):
			go func() { _, _ = io.WriteString(w, "\r") }()
		}
	}
}

// viewRecorder hosts the form in a tea program the way Form.Run does, and
// records each rendered view so the test can wait on it.
type viewRecorder struct {
	form *huh.Form
	out  *syncBuf
}

func (r viewRecorder) Init() tea.Cmd { return r.form.Init() }

func (r viewRecorder) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	_, cmd := r.form.Update(msg)
	return r, cmd
}

func (r viewRecorder) View() tea.View {
	v := r.form.View()
	r.out.set(v)
	return tea.NewView(v)
}

// syncBuf holds the form's latest rendered view for the test to poll.
type syncBuf struct {
	mu sync.Mutex
	b  string
}

func (s *syncBuf) set(v string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.b = v
}

func (s *syncBuf) get() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b
}

func (s *syncBuf) contains(text string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Contains(s.b, text)
}

// pressDown sends one Down keypress to a form field, the way a user moving
// through a select would. huh applies the new value on the keypress itself, so
// the bound pointer is up to date as soon as this returns.
//
// The keymap has to be attached by hand: a form normally hands its fields one
// when it takes ownership of them, and a field built outside a form carries a
// zero keymap whose bindings match nothing.
func pressDown(t *testing.T, f huh.Field) {
	t.Helper()
	f = f.WithKeyMap(huh.NewDefaultKeyMap())
	f.Init()
	_, _ = f.Update(tea.KeyPressMsg{Code: tea.KeyDown})
}

// The access selects are driven directly rather than through the form, so the
// group-transition race above cannot make this flaky. Each select must own its
// own value pointer: a shared one (the classic loop-variable capture) would let
// one area's choice overwrite every other area's.
func TestAccessSelects_MoveOneAreaOnly(t *testing.T) {
	c := &setupChoices{Access: map[string]string{}}
	for _, area := range devserver.MCPAreaNames() {
		c.Access[area] = "deny"
	}

	fields := accessSelects(c)
	require.Len(t, fields, len(devserver.MCPAreaNames()))

	// Fields follow MCPAreaNames' stable order, so the first one is the first
	// area alphabetically.
	first := devserver.MCPAreaNames()[0]
	pressDown(t, fields[0])
	c.collectAccess()

	assert.Equal(t, "read", c.Access[first], "one step down from deny is read")
	for _, area := range devserver.MCPAreaNames()[1:] {
		assert.Equal(t, "deny", c.Access[area], "untouched selects keep their seeded value")
	}
}

// Seeded levels survive an untouched form: every select starts on the value
// already in hamr.toml, so collecting without touching anything is a no-op.
func TestAccessSelects_PreserveSeededLevels(t *testing.T) {
	seeded := map[string]string{}
	for i, area := range devserver.MCPAreaNames() {
		seeded[area] = accessLevels[i%len(accessLevels)]
	}
	c := &setupChoices{Access: maps.Clone(seeded)}

	accessSelects(c)
	c.collectAccess()

	assert.Equal(t, seeded, c.Access)
}
