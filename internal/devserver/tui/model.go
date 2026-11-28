package tui

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/FyrmForge/hamr/internal/devserver"
	"github.com/charmbracelet/x/ansi"
)

// makefilePath is the path the command palette reads (a var so tests can
// point it elsewhere). Project-root relative — hamr dev is always invoked
// from the project root, so an unqualified "Makefile" resolves to the right
// file.
var makefilePath = "Makefile"

// Reserved rows for the chrome: status bar (1) + hint bar (1). The view
// renders status, the viewport, and hint joined by single newlines, so
// the resulting frame is exactly m.height rows tall — important because
// bubbletea's diff-based render won't clear a previously-painted row
// that the new frame doesn't cover, which is why a closing modal used
// to leave the hint bar's row blank.
const chromeRows = 2

// scrollKeyMap is the viewport key map we install in place of the bubbles
// default. The defaults bind d/b/f/u/j/k for half/page navigation, which
// would surprise users who haven't read vim/less docs. We keep arrow
// keys for line-by-line scroll and PgUp/PgDn for page scroll, and
// disable the rest by handing back empty bindings.
func scrollKeyMap() viewport.KeyMap {
	return viewport.KeyMap{
		PageDown:     key.NewBinding(key.WithKeys("pgdown")),
		PageUp:       key.NewBinding(key.WithKeys("pgup")),
		HalfPageUp:   key.NewBinding(),
		HalfPageDown: key.NewBinding(),
		Up:           key.NewBinding(key.WithKeys("up")),
		Down:         key.NewBinding(key.WithKeys("down")),
	}
}

// errorChangedMsg is emitted by the runtime when the dev server's
// ErrorState changes so the model can refresh the status line.
type errorChangedMsg struct {
	rules []string
}

// brokerEventMsg carries one event off the dev server's bus. The runtime
// subscribes to the same broker the browser dev panel reads, so the TUI
// sees builds, restarts and make runs no matter what triggered them —
// a file save, the browser, an MCP tool, or a hotkey.
type brokerEventMsg struct {
	evt devserver.SSEEvent
}

// makeRunner is the dev server's RunMake, injected rather than called
// through a stored *DevActions so tests can stub it (DevActions has no
// exported constructor).
type makeRunner func(target string) (<-chan devserver.MakeResult, func())

// actionsReadyMsg lands once per Run() when the dev server's action
// surface exists. It both delivers the make entry point and marks the end
// of a restart — a fresh DevActions means the new run is up.
type actionsReadyMsg struct {
	runMake makeRunner
}

// spinTickMsg advances the status-bar spinner. The chain is started when
// the bar enters a busy state and stops itself the moment it leaves one, so
// no tick fires — and nothing repaints — while the dev server is idle.
type spinTickMsg struct{}

// spinFrames is the braille spinner, same rotation as the CLI spinner in
// internal/cli/cmd/spinner.go.
var spinFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// spinInterval is the spinner cadence — fast enough to read as motion,
// slow enough not to repaint the status bar constantly.
const spinInterval = 100 * time.Millisecond

// spinTick schedules the next spinner frame.
func spinTick() tea.Cmd {
	return tea.Tick(spinInterval, func(time.Time) tea.Msg { return spinTickMsg{} })
}

// runFinishedMsg fires when the goroutine waiting on `make <target>`
// returns. The palette closed the moment the target was confirmed and the
// status bar tracks the run off the event bus, so the only thing left to
// report is a failure that never produced an exit code — the
// `[make:<target>] exited <n>` log line covers every other outcome.
type runFinishedMsg struct {
	target string
	msg    string // non-empty when the run failed without an exit status
}

// versionStatusMsg updates the persistent version indicator on the
// status bar.
type versionStatusMsg struct {
	status devserver.VersionStatus
	msg    string
}

// versionLabelMsg updates the version label shown on the right of the
// status bar (e.g. "v0.6.7").
type versionLabelMsg struct {
	label string
}

// versionUpdateIfOKMsg promotes status to VersionUpdate only if the
// current state is VersionOK, so a background release-check doesn't
// overwrite a more important indicator.
type versionUpdateIfOKMsg struct {
	msg string
}

// dockerStacksMsg sets the ordered list of docker compose tab names.
// The runtime sends one of these every time runDevLoop registers a
// fresh config — config reload may have added or removed entries.
type dockerStacksMsg struct {
	names []string
}

// proxyURLMsg publishes the actual reachable proxy URL once the runner
// has bound its listener. The model renders this at the end of the left
// status-bar cluster so the user always sees what hamr dev picked, even
// when [dev].port_walk shifted the listener off the configured default.
type proxyURLMsg struct {
	url string
}

// Model is the top-level bubbletea model for hamr dev.
type Model struct {
	width   int
	height  int
	ready   bool
	view    viewport.Model
	maxLogs int

	// viewMode selects which buffer the viewport renders.
	//   0          → hamrLogs
	//   1..N       → dockerLogs[dockerTabs[viewMode-1]]
	// Tab cycles forward through the list, Shift+Tab back.
	viewMode   int
	hamrLogs   []string
	dockerTabs []string            // ordered (config order) compose names
	dockerLogs map[string][]string // capped per entry

	hotkeys *HotkeySource

	palette paletteState
	// runMake dispatches `make <target>` through the dev server so its
	// output reaches every consumer (this viewport, the browser panel, MCP
	// logs.read). Nil until the runner reports its actions are up.
	runMake makeRunner

	// active is every piece of work in flight, as the label the status bar
	// shows ("building site", "make db-refresh", "starting postgres"), in
	// the order it started. Fed entirely by the event bus, so work started
	// anywhere — a file save, the browser panel, an MCP agent — shows up
	// here. One flat list rather than a field per kind: the ticker only
	// ever needs "what is happening", and every kind has the same
	// add-on-start / remove-on-finish lifecycle.
	active []string
	// restarting is set between a restart request and the next run coming
	// up. It is exclusive, not an active item: the server is tearing down,
	// so nothing else it was doing is still meaningful.
	restarting bool

	// spinFrame indexes spinFrames; spinning guards against two tick chains
	// running at once when busy states overlap (a make during a rebuild).
	spinFrame int
	spinning  bool

	help helpState

	// Search state lives per-tab. Keyed by stable identifiers so a
	// config reload that re-orders compose entries can't misalign a
	// search with the wrong buffer: hamrSearch is the single hamr-tab
	// state; dockerSearches is keyed by the compose entry name.
	hamrSearch     *searchState
	dockerSearches map[string]*searchState

	// Mouse-click line selection. Only one selection exists at a time
	// — switching tabs clears it because the stored line indices refer
	// to whichever buffer was active when the selection was made.
	selection *selectionState

	// Drag state for click-and-drag selection. Active between left
	// press and left release; while active, motion events extend the
	// selection. When the cursor is outside the viewport rows the
	// auto-scroll loop scrolls one line per tick toward it and keeps
	// extending so the user can pick a range larger than the viewport.
	drag dragState

	errors []string // current rule names with errors (for status bar)

	versionStatus devserver.VersionStatus
	versionMsg    string // e.g. "CLI is ahead of scaffold (cli v1 proj v2)"
	versionLabel  string // e.g. "v0.6.7"
	proxyURL      string // e.g. "http://localhost:3001"; empty until proxy binds

	// MCP gateway indicator state, pushed via mcpStatusMsg. mcpKnown gates
	// rendering: the indicator and the dedicated MCP tab only appear once the
	// runner reports state (i.e. a proxy is up and the gateway exists).
	mcpKnown   bool
	mcpEnabled bool
	mcpTools   int
	// mcpLogs is the dedicated MCP tab's buffer — one line per agent request,
	// fed by mcpLogMsg. mcpSearch is its per-tab search state.
	mcpLogs   []string
	mcpSearch *searchState

	// tunnelURL is the public tunnel URL while it's on ("" when off), set off
	// the tunnel_up / tunnel_down events. It replaces proxyURL in the bar.
	tunnelURL string
	// stripeMode is "mock" / "listen" / "switching" off the stripe_mode event;
	// "" when [dev.stripe] is off. Drives the S hint and the status bar.
	stripeMode string
}

// mcpStatusMsg updates the MCP gateway indicator in the status bar.
type mcpStatusMsg struct {
	enabled bool
	tools   int
}

// mcpLogMsg appends one request line to the dedicated MCP tab.
type mcpLogMsg struct {
	line string
}

// NewModel constructs a model that pushes hotkeys to the given source.
func NewModel(hotkeys *HotkeySource) *Model {
	return &Model{
		hotkeys:        hotkeys,
		maxLogs:        5000, // bounded per buffer to keep memory predictable
		dockerLogs:     make(map[string][]string),
		dockerSearches: make(map[string]*searchState),
	}
}

// activeSelection returns the lazily-allocated selection state. A
// single state covers the whole TUI because switching tabs clears
// the selection — the stored buffer indices wouldn't be meaningful
// against a different tab's buffer.
func (m *Model) activeSelection() *selectionState {
	if m.selection == nil {
		m.selection = &selectionState{}
	}
	return m.selection
}

// activeSearch returns the search state for the current tab, lazily
// allocating it. Per-tab so cycling away and back preserves the query
// and match cursor; keyed by stable identifier (hamr → singleton,
// docker → compose name) so config reloads that re-order entries
// can't misalign state with the wrong buffer.
func (m *Model) activeSearch() *searchState {
	if m.viewMode == 0 {
		if m.hamrSearch == nil {
			m.hamrSearch = &searchState{}
		}
		return m.hamrSearch
	}
	if m.viewMode == m.mcpTabIndex() {
		if m.mcpSearch == nil {
			m.mcpSearch = &searchState{}
		}
		return m.mcpSearch
	}
	ix := m.viewMode - 1
	if ix < 0 || ix >= len(m.dockerTabs) {
		// Out-of-range tab — fall back to the hamr search to keep the
		// model in a consistent state. Caller-side validation should
		// have prevented this.
		if m.hamrSearch == nil {
			m.hamrSearch = &searchState{}
		}
		return m.hamrSearch
	}
	name := m.dockerTabs[ix]
	s, ok := m.dockerSearches[name]
	if !ok {
		s = &searchState{}
		m.dockerSearches[name] = s
	}
	return s
}

// Init implements tea.Model.
// Init asks the terminal for its background colour so the palette can follow
// light/dark themes (no init-time terminal query, unlike lipgloss/compat).
func (m *Model) Init() tea.Cmd { return tea.RequestBackgroundColor }

// Update implements tea.Model.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		viewportH := max(msg.Height-chromeRows, 1)
		if !m.ready {
			m.view = viewport.New(viewport.WithWidth(msg.Width), viewport.WithHeight(viewportH))
			m.view.KeyMap = scrollKeyMap()
			m.setViewContent(strings.Join(m.currentLogs(), "\n"))
			m.view.GotoBottom()
			m.ready = true
		} else {
			atBottom := m.view.AtBottom()
			m.view.SetWidth(msg.Width)
			m.view.SetHeight(viewportH)
			m.refreshViewport()
			if atBottom {
				m.view.GotoBottom()
			}
		}
		return m, nil

	case LogLineMsg:
		m.appendHamrLog(string(msg))
		return m, nil

	case DockerLogLineMsg:
		m.appendDockerLog(msg.Name, msg.Line)
		return m, nil

	case dockerStacksMsg:
		m.setDockerTabs(msg.names)
		return m, nil

	case errorChangedMsg:
		m.errors = msg.rules
		return m, nil

	case brokerEventMsg:
		m.applyBrokerEvent(msg.evt)
		return m, m.spinIfBusy()

	case spinTickMsg:
		if !m.busy() {
			m.spinning = false
			return m, nil
		}
		m.spinFrame++
		return m, spinTick()

	case actionsReadyMsg:
		m.runMake = msg.runMake
		// A fresh action surface means the new run is up. Anything the old
		// one had in flight died with it, and this arrives before the new
		// run's first build event, so dropping the list is safe on startup
		// too.
		m.restarting = false
		m.active = nil
		// Going idle without passing through a tick would otherwise latch
		// spinning true with no chain left to clear it — and spinIfBusy would
		// then refuse to start one for the rest of the session.
		m.spinning = false
		return m, nil

	case runFinishedMsg:
		// EvMakeDone rides the SSE bus, which drops events when a chatty
		// target floods it; this message arrives once per run regardless.
		m.deactivate("make " + msg.target)
		if msg.msg != "" {
			return m, func() tea.Msg { return LogLineMsg(msg.msg) }
		}
		return m, nil

	case versionStatusMsg:
		m.versionStatus = msg.status
		m.versionMsg = msg.msg
		return m, nil

	case versionLabelMsg:
		m.versionLabel = msg.label
		return m, nil

	case versionUpdateIfOKMsg:
		if m.versionStatus == devserver.VersionOK {
			m.versionStatus = devserver.VersionUpdate
			m.versionMsg = msg.msg
		}
		return m, nil

	case proxyURLMsg:
		m.proxyURL = msg.url
		return m, nil

	case mcpStatusMsg:
		m.mcpKnown = true
		m.mcpEnabled = msg.enabled
		m.mcpTools = msg.tools
		return m, nil

	case mcpLogMsg:
		m.appendMCPLog(msg.line)
		return m, nil

	case tea.BackgroundColorMsg:
		applyPalette(msg.IsDark())
		return m, nil

	case tea.PasteMsg:
		return m.handlePaste(msg.Content)

	case tea.KeyPressMsg:
		return m.handleKey(msg)

	case tea.MouseReleaseMsg:
		// Release ends an in-flight drag regardless of modal state, so a
		// modal opening mid-drag can't leave the drag stuck active.
		m.endDrag()
		return m, nil

	case tea.MouseClickMsg:
		// Modal overlays own input — a click under a modal would otherwise
		// start a selection in the log pane behind it.
		if m.help.active() || m.palette.active() || !m.ready {
			return m, nil
		}
		// Left button press starts a drag (with modifier semantics).
		if msg.Button == tea.MouseLeft {
			return m, m.startDrag(msg)
		}
		return m, nil

	case tea.MouseMotionMsg:
		if m.help.active() || m.palette.active() || !m.ready {
			return m, nil
		}
		// Left-button motion extends the drag.
		if msg.Button == tea.MouseLeft {
			return m, m.continueDrag(msg)
		}
		return m, nil

	case tea.MouseWheelMsg:
		// Modal overlays own input — wheel under a modal would otherwise
		// scroll the log pane behind it, which is disorienting.
		if m.help.active() || m.palette.active() || !m.ready {
			return m, nil
		}
		var cmd tea.Cmd
		m.view, cmd = m.view.Update(msg)
		return m, cmd

	case dragScrollMsg:
		return m, m.tickDrag()
	}
	return m, nil
}

func (m *Model) handleKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := msg.String()

	// Help is the outermost modal — always closeable on any key, never
	// blocks ctrl+c. Take it before the palette so '?' typed into the palette
	// doesn't accidentally toggle help.
	if m.help.active() {
		if key == "ctrl+c" {
			m.hotkeys.Send(devserver.HotkeyQuit)
			return m, nil
		}
		m.help.handleKey(key)
		return m, nil
	}

	// The palette owns the keyboard while open — but only until an entry is
	// confirmed, at which point it closes and the keyboard comes back. Ctrl+C
	// still quits from inside it.
	if m.palette.active() {
		if key == "ctrl+c" {
			m.hotkeys.Send(devserver.HotkeyQuit)
			return m, nil
		}
		decision := m.palette.handleKey(key, printableRune(msg))
		if decision.trigger {
			e := decision.entry
			if e.key != "" {
				// Replaying through runBinding skips the search/selection guards,
				// so palette entries must not use keys those guards claim
				// (y, n, N, f, esc).
				cmd, _ := m.runBinding(e.key)
				return m, cmd
			}
			if e.target != "" {
				return m, m.dispatchRun(e.target)
			}
		}
		return m, nil
	}

	// While the user is typing a search query, all key input is the
	// query — no other binding can fire. Ctrl+C still quits.
	if s := m.activeSearch(); s.prompting() {
		return m.handleSearchPrompt(s, msg)
	}

	// Selection takes priority over the search-active esc handler so
	// "esc clears the most recent thing the user did" reads naturally
	// when both states are live: first esc drops the selection, a
	// second esc clears the search.
	if sel := m.activeSelection(); sel.hasAny() {
		switch key {
		case "y":
			m.copySelection()
			return m, nil
		case "esc":
			sel.clear()
			m.refreshViewport()
			return m, nil
		}
	}

	// Active (committed) search adds n/N navigation, esc clears, f
	// toggles the filter view, and `/` re-opens; everything else falls
	// through to the normal map so r/o/c/d/Tab still work mid-search.
	if s := m.activeSearch(); s.stage == searchActive {
		switch key {
		case "n":
			s.next()
			m.onSearchCursorChange()
			return m, nil
		case "N":
			s.prev()
			m.onSearchCursorChange()
			return m, nil
		case "f":
			s.toggleFilter()
			m.refreshViewport()
			m.onSearchCursorChange()
			return m, nil
		case "esc":
			s.cancel()
			m.refreshViewport()
			return m, nil
		}
	}

	if cmd, ok := m.runBinding(key); ok {
		return m, cmd
	}

	// Forward navigation keys to the viewport so PageUp/PageDown/Home/End
	// scroll the log pane.
	if m.ready {
		var cmd tea.Cmd
		m.view, cmd = m.view.Update(msg)
		return m, cmd
	}
	return m, nil
}

// makePrefix is the name prefix of make entries, and what `m` pre-types.
const makePrefix = "make:"

// paletteEntries lists everything the command palette offers: the hamr
// commands (gated like their hint-bar counterparts used to be), then one
// entry per Makefile target. The Makefile is read lazily on each open so
// newly added targets show up without a restart.
func (m *Model) paletteEntries() []paletteEntry {
	entries := []paletteEntry{
		{name: "rebuild", key: "r"},
		{name: "restart", key: "R"},
		{name: "open browser", key: "o"},
		{name: "clear logs", key: "c"},
	}
	if m.mcpKnown {
		entries = append(entries, paletteEntry{name: "toggle mcp", key: "M"})
	}
	if m.proxyURL != "" {
		entries = append(entries, paletteEntry{name: "toggle tunnel", key: "T"})
	}
	if m.stripeMode != "" {
		entries = append(entries, paletteEntry{name: "stripe mode", key: "S"})
	}
	entries = append(entries,
		paletteEntry{name: "help", key: "?"},
		paletteEntry{name: "quit", key: "q"},
	)
	// No Makefile is normal, not an error worth logging.
	if !makefileExists() {
		return entries
	}
	targets, err := devserver.MakefileTargetsFromPath(makefilePath)
	if err != nil {
		m.appendHamrLog("[hamr:tui] makefile: " + err.Error())
		return entries
	}
	for _, t := range targets {
		entries = append(entries, paletteEntry{name: makePrefix + t, target: t})
	}
	return entries
}

// runBinding runs the action bound to a single hotkey. The bool reports
// whether the key is bound at all; unbound keys fall through to the viewport.
// The command palette replays hamr commands through here, so a palette entry
// and its hotkey can never drift apart.
func (m *Model) runBinding(key string) (tea.Cmd, bool) {
	switch key {
	case "ctrl+c", "q":
		// Send through the hotkey channel so the runner shuts down
		// gracefully (stops compose, kills children). The bubbletea
		// program will be quit by the runtime once Runner.Run returns.
		m.hotkeys.Send(devserver.HotkeyQuit)
		return nil, true
	case "r":
		m.hotkeys.Send(devserver.HotkeyRebuild)
		return nil, true
	case "R":
		// Full restart: the runner unwinds (stopping children, compose and the
		// proxy) and the dev loop re-runs it from scratch. The TUI process and
		// its log buffers survive, so the restart is visible in place.
		m.hotkeys.Send(devserver.HotkeyRestart)
		return nil, true
	case "o":
		m.hotkeys.Send(devserver.HotkeyOpenBrowser)
		return nil, true
	case "c":
		// Clear the active tab's buffer in place — entirely a TUI-side
		// concern, no runner involvement.
		m.clearActiveLog()
		return nil, true
	case ":":
		m.palette.open(m.paletteEntries(), "")
		return nil, true
	case "m":
		// The palette pre-filtered to Makefile targets. A missing Makefile
		// or one without targets leaves the keypress a no-op (matches the
		// hint-bar gating).
		m.palette.open(m.paletteEntries(), makePrefix)
		if len(m.palette.filtered()) == 0 {
			m.palette.close()
		}
		return nil, true
	case "M":
		// Toggle the MCP gateway kill-switch (runtime only; doesn't touch
		// hamr.toml). The runner flips the gateway and pushes new state back
		// via mcpStatusMsg, so the indicator reflects the result.
		m.hotkeys.Send(devserver.HotkeyMCPToggle)
		return nil, true
	case "T":
		// Toggle the public tunnel ([dev.tunnel]). The runner pushes the URL
		// (or "" when off) back via tunnel_up / tunnel_down on the event bus.
		m.hotkeys.Send(devserver.HotkeyTunnelToggle)
		return nil, true
	case "S":
		// Flip [dev.stripe] mock ⇄ listen. The runner reports progress and
		// the result back via stripe_mode on the event bus.
		m.hotkeys.Send(devserver.HotkeyStripeMode)
		return nil, true
	case "?":
		m.help.toggle()
		return nil, true
	case "/":
		m.activeSearch().open()
		m.refreshViewport()
		return nil, true
	case "tab":
		m.cycleTab(true)
		return nil, true
	case "shift+tab":
		m.cycleTab(false)
		return nil, true
	case "enter":
		if m.ready {
			m.view.GotoBottom()
		}
		return nil, true
	}
	return nil, false
}

// setViewContent wraps content to the current viewport width before
// handing it to the bubbles viewport. Centralising the wrap here keeps
// every render path (initial paint, refresh, tab cycle, clear) in
// sync — bubbletea's viewport doesn't soft-wrap, so without this long
// log lines get clipped at the right edge.
func (m *Model) setViewContent(content string) {
	m.view.SetContent(wrapForView(content, m.view.Width()))
}

// appendCapped pushes a line into a bounded buffer, dropping the oldest
// entries once the limit is reached.
func appendCapped(buf []string, line string, max int) []string {
	buf = append(buf, line)
	if len(buf) > max {
		buf = buf[len(buf)-max:]
	}
	return buf
}

// appendHamrLog records a line into the hamr buffer, refreshing any
// active search's match list, and repaints the viewport when the hamr
// tab is the one currently visible. Background tabs still update
// their search counter so cycling back surfaces an accurate "[k/n]".
// When the bounded buffer trims its head the active selection is
// shifted in lockstep so its line indices stay aligned.
func (m *Model) appendHamrLog(line string) {
	before := len(m.hamrLogs)
	m.hamrLogs = appendCapped(m.hamrLogs, line, m.maxLogs)
	evicted := before + 1 - len(m.hamrLogs)
	if evicted > 0 && m.viewMode == 0 {
		m.activeSelection().shiftEvicted(evicted)
	}
	if s := m.hamrSearch; s != nil && s.active() {
		s.recompute(m.hamrLogs, evicted)
	}
	if m.viewMode == 0 {
		m.refreshViewport()
	}
}

// appendDockerLog records a line into the named docker buffer with
// the same active/background semantics as appendHamrLog. A line for
// an unregistered tab is still buffered: once dockerStacksMsg
// announces the name, the existing content shows up on Tab cycle.
// Selection-shift mirrors the hamr path — only the visible tab's
// selection cares, since switching tabs clears it anyway.
func (m *Model) appendDockerLog(name, line string) {
	before := len(m.dockerLogs[name])
	m.dockerLogs[name] = appendCapped(m.dockerLogs[name], line, m.maxLogs)
	tabIx := m.dockerTabIndex(name)
	evicted := before + 1 - len(m.dockerLogs[name])
	if evicted > 0 && tabIx >= 0 && m.viewMode == tabIx+1 {
		m.activeSelection().shiftEvicted(evicted)
	}
	if s, ok := m.dockerSearches[name]; ok && s.active() {
		s.recompute(m.dockerLogs[name], evicted)
	}
	if tabIx >= 0 && m.viewMode == tabIx+1 {
		m.refreshViewport()
	}
}

// mcpTabIndex returns the viewMode index of the dedicated MCP tab, or -1 when
// no MCP gateway is known. The MCP tab always sits last (after the docker
// tabs), so docker indexing (viewMode-1) is unaffected.
func (m *Model) mcpTabIndex() int {
	if !m.mcpKnown {
		return -1
	}
	return 1 + len(m.dockerTabs)
}

// tabCount is the total number of tabs: hamr + docker stacks + the MCP tab.
func (m *Model) tabCount() int {
	n := 1 + len(m.dockerTabs)
	if m.mcpKnown {
		n++
	}
	return n
}

// MCP-tab line styling mirrors the hamr text logger: a colored tag and a
// colored level/outcome for problems, with the message left plain — not a
// whole-line wash. Defined once to avoid re-allocating styles per line.
var (
	mcpTagStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("#39c5cf")).Bold(true) // tag, bold cyan
	mcpErrorStyle  = lipgloss.NewStyle().Foreground(colorWarn)
	mcpDeniedStyle = lipgloss.NewStyle().Foreground(colorErr).Bold(true)
)

// styleMCPLine colors only the `[mcp]` tag and (for DENIED/ERROR) the outcome
// segment after the final " → ", leaving the timestamp, tool, and args plain —
// the same convention as the dev logger ([hamr:*] tag + warn/error level).
// "ok" outcomes stay uncolored, matching the logger leaving Info uncolored. The
// styled string is stored, matching how docker/hamr buffers hold ANSI; search
// keywords stay contiguous so substring matching still works.
func styleMCPLine(line string) string {
	line = strings.Replace(line, "[mcp]", mcpTagStyle.Render("[mcp]"), 1)
	const sep = " → "
	i := strings.LastIndex(line, sep)
	if i < 0 {
		return line
	}
	head, outcome := line[:i+len(sep)], line[i+len(sep):]
	switch {
	case strings.HasPrefix(outcome, "DENIED"):
		return head + mcpDeniedStyle.Render(outcome)
	case strings.HasPrefix(outcome, "ERROR"):
		return head + mcpErrorStyle.Render(outcome)
	default:
		return line
	}
}

// appendMCPLog records a request line into the MCP buffer with the same
// active/background refresh semantics as the docker tabs.
func (m *Model) appendMCPLog(line string) {
	line = styleMCPLine(line)
	before := len(m.mcpLogs)
	m.mcpLogs = appendCapped(m.mcpLogs, line, m.maxLogs)
	evicted := before + 1 - len(m.mcpLogs)
	active := m.viewMode == m.mcpTabIndex()
	if evicted > 0 && active {
		m.activeSelection().shiftEvicted(evicted)
	}
	if s := m.mcpSearch; s != nil && s.active() {
		s.recompute(m.mcpLogs, evicted)
	}
	if active {
		m.refreshViewport()
	}
}

// dockerTabIndex returns the position of name inside dockerTabs or -1
// if not registered.
func (m *Model) dockerTabIndex(name string) int {
	for i, n := range m.dockerTabs {
		if n == name {
			return i
		}
	}
	return -1
}

// setDockerTabs replaces the tab list. The active tab is tracked by index
// (viewMode), but the selection refers to a buffer keyed by NAME — so a reorder
// would silently switch the active stack's buffer under a stale selection and
// leave the tab title and viewport content disagreeing. To avoid that we follow
// the active stack by name: it moves to its new index (the selection stays
// valid, same buffer), and only when the active stack is actually removed do we
// fall back to the hamr tab and clear the now-meaningless selection.
func (m *Model) setDockerTabs(names []string) {
	// The MCP tab sits after the docker tabs, so changing the docker count
	// shifts its index — follow it explicitly when it's the active tab.
	wasMCP := m.viewMode == m.mcpTabIndex()

	var activeName string
	if m.viewMode > 0 && m.viewMode-1 < len(m.dockerTabs) {
		activeName = m.dockerTabs[m.viewMode-1]
	}

	m.dockerTabs = append(m.dockerTabs[:0], names...)

	if wasMCP {
		m.viewMode = m.mcpTabIndex()
		if m.ready {
			m.refreshViewport()
		}
		return
	}

	if activeName == "" {
		return // hamr tab is active; a docker reorder doesn't affect it
	}

	newIx := m.dockerTabIndex(activeName)
	if newIx < 0 {
		// Active stack removed — reset to hamr and drop its stale selection.
		m.viewMode = 0
		m.activeSelection().clear()
		if m.ready {
			m.refreshViewport()
		}
		return
	}
	if newMode := newIx + 1; newMode != m.viewMode {
		// Same stack, new position — follow it. The selection still refers to
		// this stack's buffer (keyed by name), so it remains valid.
		m.viewMode = newMode
		if m.ready {
			m.refreshViewport()
		}
	}
}

// currentLogs returns the buffer the viewport should be rendering for
// the active tab.
func (m *Model) currentLogs() []string {
	if m.viewMode == 0 {
		return m.hamrLogs
	}
	if m.viewMode == m.mcpTabIndex() {
		return m.mcpLogs
	}
	ix := m.viewMode - 1
	if ix < 0 || ix >= len(m.dockerTabs) {
		return nil
	}
	return m.dockerLogs[m.dockerTabs[ix]]
}

// refreshViewport repaints the viewport with the active tab's contents.
// Auto-scroll-to-bottom is preserved when the user is already at the
// bottom — but suspended whenever a search OR a selection is active,
// because either case implies the user is reading something specific
// and shouldn't have their view yanked by incoming logs.
func (m *Model) refreshViewport() {
	if !m.ready {
		return
	}
	atBottom := m.view.AtBottom()
	perLine, bufferIx := m.renderedLines()
	sel := m.activeSelection()
	content := renderWithSelection(perLine, bufferIx, sel, m.view.Width())
	m.view.SetContent(content)
	if atBottom && !m.activeSearch().active() && !sel.hasAny() {
		m.view.GotoBottom()
	}
}

// renderedLines returns the per-line strings the viewport should show
// alongside the buffer-line index each entry corresponds to. The
// parallel index slice is what selection rendering uses to know which
// rendered rows belong to a selected logical buffer line — important
// because filter mode reorders/omits lines, so a rendered row's
// position is no longer the same as its buffer position.
func (m *Model) renderedLines() ([]string, []int) {
	logs := m.currentLogs()
	s := m.activeSearch()
	if !s.active() {
		ix := identityIndex(len(logs))
		return logs, ix
	}
	if s.filtering && s.stage == searchActive && len(s.matches) > 0 {
		order := s.matchedLineOrder()
		out := make([]string, 0, len(order))
		ix := make([]int, 0, len(order))
		byLine := groupMatchesByLine(s.matches)
		cur := s.currentMatch()
		for _, lineIx := range order {
			if lineIx < 0 || lineIx >= len(logs) {
				continue
			}
			out = append(out, renderHighlightLine(logs[lineIx], byLine[lineIx], cur))
			ix = append(ix, lineIx)
		}
		return out, ix
	}
	// Inline highlight: every buffer line is emitted; lines without
	// matches pass through unchanged so cost is bounded by hit count.
	byLine := groupMatchesByLine(s.matches)
	cur := s.currentMatch()
	out := make([]string, len(logs))
	for i, line := range logs {
		out[i] = renderHighlightLine(line, byLine[i], cur)
	}
	return out, identityIndex(len(logs))
}

// identityIndex returns [0, 1, ..., n-1]. Used as the parallel
// buffer-index slice when the rendered per-line slice is just the
// buffer in order.
func identityIndex(n int) []int {
	ix := make([]int, n)
	for i := range ix {
		ix[i] = i
	}
	return ix
}

// handleSearchPrompt routes keystrokes while the user is typing a
// query. Each rune mutates the query and immediately triggers a live
// recompute + viewport refresh + scroll-to-first-match — no waiting
// for Enter to "see" results. Enter just locks the query in so n/N
// start navigating instead of being treated as more query input;
// matches are already there. Esc cancels; Ctrl+C still quits the dev
// server. Other control keys are intentional no-ops.
func (m *Model) handleSearchPrompt(s *searchState, msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "ctrl+c":
		m.hotkeys.Send(devserver.HotkeyQuit)
		return m, nil
	case "enter":
		s.commit(m.currentLogs())
		m.refreshViewport()
		m.onSearchCursorChange()
		return m, nil
	case "esc":
		s.cancel()
		m.refreshViewport()
		return m, nil
	case "backspace":
		s.backspace()
		m.applyLiveSearch(s)
		return m, nil
	}
	// Typed text (space included); control and named keys carry no Text.
	if msg.Text != "" {
		for _, r := range msg.Text {
			if r >= 0x20 && r != 0x7f {
				s.appendRune(r)
			}
		}
		m.applyLiveSearch(s)
		return m, nil
	}
	return m, nil
}

// handlePaste feeds pasted text into the open search prompt or command
// palette, applying the same filtering as typed input (control chars,
// including newlines, are dropped). Paste is ignored otherwise.
func (m *Model) handlePaste(content string) (tea.Model, tea.Cmd) {
	clean := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, content)
	if clean == "" || m.help.active() {
		return m, nil
	}
	if m.palette.active() {
		m.palette.query += clean
		m.palette.cursor = 0
		return m, nil
	}
	if s := m.activeSearch(); s.prompting() {
		for _, r := range clean {
			s.appendRune(r)
		}
		m.applyLiveSearch(s)
	}
	return m, nil
}

// applyLiveSearch is the per-keystroke pipeline: recompute matches
// against the current buffer, refresh the viewport (so highlights
// follow the typed prefix), and scroll to the first match. While
// prompting the cursor always sits at hit 0 (incremental search
// always shows the earliest occurrence).
func (m *Model) applyLiveSearch(s *searchState) {
	s.recompute(m.currentLogs(), 0)
	m.refreshViewport()
	if !m.ready || len(s.matches) == 0 {
		return
	}
	target := max(m.matchVisualRow()-m.view.Height()/2, 0)
	m.view.SetYOffset(target)
}

// onSearchCursorChange repositions the viewport so the current match
// is centred (or at least visible) and re-renders highlights — the
// "current" hit needs the brighter style than the others. In filter
// mode the "line" we centre on is the row index inside the filtered
// view, not the original buffer line.
func (m *Model) onSearchCursorChange() {
	m.refreshViewport()
	if !m.ready {
		return
	}
	s := m.activeSearch()
	if !s.active() || len(s.matches) == 0 {
		return
	}
	target := max(m.matchVisualRow()-m.view.Height()/2, 0)
	m.view.SetYOffset(target)
}

// matchVisualRow returns the first visual (hard-wrapped) row occupied by the
// rendered line that holds the current search match. SetYOffset works in visual
// rows, but match positions are buffer-line indices — without this conversion a
// long wrapped line above the match pushes the "centred" target off-screen.
// Works in both filter and full views: in filter view renderedLines() already
// returns only the visible lines, and the match's buffer index is one of them.
func (m *Model) matchVisualRow() int {
	perLine, bufferIx := m.renderedLines()
	target := m.activeSearch().currentMatch().line
	width := m.view.Width()
	row := 0
	for pos, bi := range bufferIx {
		if bi == target {
			return row
		}
		row += visualRowCount(perLine[pos], width)
	}
	return row
}

// renderHighlightLine emits one log line with the search-match ANSI
// inserted in place. Lines without matches return unchanged so the
// caller can use this on every entry without paying for builders on
// the no-hit case.
func renderHighlightLine(line string, ms []searchMatch, cur searchMatch) string {
	if len(ms) == 0 {
		return line
	}
	var b strings.Builder
	writeLineWithHighlights(&b, line, ms, cur)
	return b.String()
}

func groupMatchesByLine(matches []searchMatch) map[int][]searchMatch {
	out := make(map[int][]searchMatch, len(matches))
	for _, m := range matches {
		out[m.line] = append(out[m.line], m)
	}
	return out
}

func writeLineWithHighlights(b *strings.Builder, line string, ms []searchMatch, cur searchMatch) {
	if len(ms) == 0 {
		b.WriteString(line)
		return
	}
	prev := 0
	for _, mt := range ms {
		if mt.start > len(line) {
			break
		}
		end := min(mt.end, len(line))
		b.WriteString(line[prev:mt.start])
		// Escapes inside the match would end the highlight early.
		text := ansi.Strip(line[mt.start:end])
		if mt.line == cur.line && mt.start == cur.start {
			b.WriteString(searchCurrent.Render(text))
		} else {
			b.WriteString(searchHighlight.Render(text))
		}
		prev = end
	}
	b.WriteString(line[prev:])
}

// clearActiveLog empties the buffer for the currently visible tab and
// resets the viewport. Any line selection is dropped — the indices it
// holds would point into a now-empty buffer.
func (m *Model) clearActiveLog() {
	if m.viewMode == 0 {
		m.hamrLogs = m.hamrLogs[:0]
	} else if m.viewMode == m.mcpTabIndex() {
		m.mcpLogs = m.mcpLogs[:0]
	} else if ix := m.viewMode - 1; ix >= 0 && ix < len(m.dockerTabs) {
		m.dockerLogs[m.dockerTabs[ix]] = nil
	}
	m.activeSelection().clear()
	// Recompute the active search against the now-empty buffer; otherwise its
	// match list (and the [k/n] counter + n/N targets) would stay frozen at the
	// pre-clear state until the next appended line triggers a recompute.
	if s := m.activeSearch(); s.active() {
		s.recompute(m.currentLogs(), 0)
	}
	if m.ready {
		m.setViewContent("")
	}
}

// dragState tracks an in-flight click-and-drag selection. Active
// runs from the left-press that started the drag through to the
// release that ends it; extend gates whether motion events grow the
// selection (true for plain/shift drag, false for ctrl drag — ctrl
// is a one-shot toggle, not a range gesture). lastY is the most
// recent reported screen Y, used by the auto-scroll tick to keep
// extending toward the cursor between motion events.
type dragState struct {
	active  bool
	extend  bool
	lastY   int
	ticking bool // an auto-scroll tick chain is in flight (prevents duplicates)
}

// dragScrollMsg fires on a tea.Tick while the cursor sits past the
// viewport edge during an active extending drag. Each firing scrolls
// one line in the direction of the cursor and re-extends the
// selection, then schedules another firing if the cursor is still
// past the edge and the viewport hasn't hit its scroll limit.
type dragScrollMsg struct{}

// dragScrollInterval is the cadence of the auto-scroll loop. Fast
// enough to feel responsive when dragging past the edge but slow
// enough that 5000-line buffers don't blink past in half a second.
const dragScrollInterval = 50 * time.Millisecond

// startDrag responds to a left-press inside the viewport rows. The
// modifier mapping mirrors VS Code / Finder: plain replaces the
// selection with the clicked line, shift extends from the existing
// anchor, ctrl toggles one line in/out. Press above the status bar or
// below the hint bar is ignored. After the press the drag state is
// armed so subsequent motion events extend the selection.
// rangeVisibleSet returns the set of buffer indices currently visible, but
// only when the active search is in filter mode — otherwise nil, meaning a
// range selection covers every index between its endpoints. In filter view the
// hidden non-matching lines between two visible rows must be excluded so a
// drag/shift-click doesn't copy lines the user can't see.
func (m *Model) rangeVisibleSet() map[int]bool {
	s := m.activeSearch()
	if !s.filtering || s.stage != searchActive {
		return nil
	}
	order := s.matchedLineOrder()
	if len(order) == 0 {
		return nil
	}
	vis := make(map[int]bool, len(order))
	for _, ix := range order {
		vis[ix] = true
	}
	return vis
}

func (m *Model) startDrag(msg tea.MouseClickMsg) tea.Cmd {
	if msg.Y < 1 || msg.Y >= m.height-1 {
		return nil
	}
	line := m.lineAtScreenY(msg.Y, false)
	if line < 0 {
		return nil
	}
	sel := m.activeSelection()
	switch {
	case msg.Mod.Contains(tea.ModShift):
		sel.clickRange(line, m.rangeVisibleSet())
	case msg.Mod.Contains(tea.ModCtrl):
		sel.clickToggle(line)
	default:
		sel.clickPlain(line)
	}
	m.refreshViewport()
	m.drag = dragState{active: true, extend: !msg.Mod.Contains(tea.ModCtrl), lastY: msg.Y}
	return m.startAutoScroll()
}

// continueDrag responds to motion events with the left button held.
// Plain/shift drags grow the selection to the line currently under
// the cursor (clamped to the topmost/bottommost visible line when the
// cursor is past the edge). Ctrl drags are no-ops — the ctrl gesture
// is a single-line toggle, not a range.
func (m *Model) continueDrag(msg tea.MouseMotionMsg) tea.Cmd {
	if !m.drag.active || !m.drag.extend {
		return nil
	}
	m.drag.lastY = msg.Y
	if line := m.lineAtScreenY(msg.Y, true); line >= 0 {
		m.activeSelection().clickRange(line, m.rangeVisibleSet())
		m.refreshViewport()
	}
	return m.startAutoScroll()
}

// endDrag clears the drag state. Called on left-release and also
// pre-emptively when a modal opens — a stuck drag would surprise
// the next click.
func (m *Model) endDrag() {
	m.drag = dragState{}
}

// tickDrag handles a dragScrollMsg: scroll one line toward the
// cursor, extend the selection to the new edge line, and schedule
// the next tick if the drag is still past the edge. Returns nil to
// stop the loop when the drag has ended, the cursor moved back inside
// the viewport, or the viewport hit its scroll limit.
func (m *Model) tickDrag() tea.Cmd {
	if !m.drag.active || !m.drag.extend {
		m.drag.ticking = false
		return nil
	}
	switch m.dragEdge() {
	case -1:
		if m.view.AtTop() {
			m.drag.ticking = false
			return nil
		}
		m.view.SetYOffset(m.view.YOffset() - 1)
	case 1:
		if m.view.AtBottom() {
			m.drag.ticking = false
			return nil
		}
		m.view.SetYOffset(m.view.YOffset() + 1)
	default:
		m.drag.ticking = false
		return nil
	}
	if line := m.lineAtScreenY(m.drag.lastY, true); line >= 0 {
		m.activeSelection().clickRange(line, m.rangeVisibleSet())
		m.refreshViewport()
	}
	return m.continueAutoScroll()
}

// autoScrollTick returns a tick command when the drag cursor is past a viewport
// edge and the viewport can still scroll in that direction, else nil.
func (m *Model) autoScrollTick() tea.Cmd {
	if !m.drag.active || !m.drag.extend {
		return nil
	}
	switch m.dragEdge() {
	case -1:
		if m.view.AtTop() {
			return nil
		}
	case 1:
		if m.view.AtBottom() {
			return nil
		}
	default:
		return nil
	}
	return tea.Tick(dragScrollInterval, func(time.Time) tea.Msg { return dragScrollMsg{} })
}

// startAutoScroll begins an auto-scroll tick chain if one isn't already running.
// Called from drag-start and every motion event, so repeated drags past the
// edge can't each spawn a self-perpetuating chain (which would multiply the
// scroll speed without bound). The `ticking` flag is cleared by continueAutoScroll
// when the chain ends, or by endDrag.
func (m *Model) startAutoScroll() tea.Cmd {
	if m.drag.ticking {
		return nil
	}
	cmd := m.autoScrollTick()
	if cmd != nil {
		m.drag.ticking = true
	}
	return cmd
}

// continueAutoScroll schedules the next tick of the running chain, or ends it
// (clearing `ticking`) when there's nothing left to scroll. Called only from
// tickDrag, i.e. from within the chain itself.
func (m *Model) continueAutoScroll() tea.Cmd {
	cmd := m.autoScrollTick()
	if cmd == nil {
		m.drag.ticking = false
	}
	return cmd
}

// dragEdge classifies the most recent drag Y: -1 if above the
// viewport, +1 if below, 0 if inside.
func (m *Model) dragEdge() int {
	switch {
	case m.drag.lastY < 1:
		return -1
	case m.drag.lastY >= m.height-1:
		return 1
	default:
		return 0
	}
}

// lineAtScreenY converts a screen Y to a buffer line index. Y values
// inside the viewport translate via the wrap-aware row map; values
// outside are clamped to the topmost or bottommost visible line so a
// drag past the edge keeps extending against the boundary line until
// auto-scroll reveals more. Returns -1 when the buffer is empty.
//
// clampPastEnd controls what happens when the row lands past the rendered
// content (a short buffer leaves empty rows below): a drag clamps to the last
// line so it keeps extending against the boundary, but an initial click must
// return -1 (ignore) — clicking the empty void below the log shouldn't select
// the last line.
func (m *Model) lineAtScreenY(y int, clampPastEnd bool) int {
	perLine, bufferIx := m.renderedLines()
	if len(perLine) == 0 {
		return -1
	}
	var visualRow int
	switch {
	case y < 1:
		visualRow = m.view.YOffset()
	case y >= m.height-1:
		visualRow = m.view.YOffset() + m.view.Height() - 1
	default:
		visualRow = (y - 1) + m.view.YOffset()
	}
	pos := visualRowToLine(perLine, m.view.Width(), visualRow)
	if pos < 0 || pos >= len(bufferIx) {
		if !clampPastEnd {
			return -1
		}
		// Drag past the rendered content — clamp to the last line so the
		// drag still extends to it.
		return bufferIx[len(bufferIx)-1]
	}
	return bufferIx[pos]
}

// copySelection writes the active selection's lines to the system
// clipboard as plaintext. On error (xclip / wl-copy / pbcopy missing)
// the failure surfaces as a hamr-tab log line so the user can see
// what went wrong instead of a silent no-op. On success the selection
// is cleared — keeping it would offer nothing the user couldn't
// reproduce by re-clicking.
func (m *Model) copySelection() {
	sel := m.activeSelection()
	if !sel.hasAny() {
		return
	}
	if err := sel.copyToClipboard(m.currentLogs()); err != nil {
		m.appendHamrLog("[hamr:tui] clipboard: " + err.Error())
		return
	}
	sel.clear()
	m.refreshViewport()
}

// cycleTab advances the viewMode forward or backward through the tab
// list. Switching to a tab always jumps to the bottom of its buffer —
// preserving per-tab scroll position is a nice-to-have we can revisit.
// If the destination tab has an active search, refreshViewport applies
// its highlights and we don't auto-scroll, so the prior cursor match
// stays in view. Any active line selection is dropped — its indices
// referred to the previous tab's buffer.
func (m *Model) cycleTab(forward bool) {
	total := m.tabCount()
	if total <= 1 {
		return
	}
	m.activeSelection().clear()
	if forward {
		m.viewMode = (m.viewMode + 1) % total
	} else {
		m.viewMode = (m.viewMode - 1 + total) % total
	}
	if !m.ready {
		return
	}
	if s := m.activeSearch(); s.active() {
		m.refreshViewport()
		m.onSearchCursorChange()
		return
	}
	m.refreshViewport()
	m.view.GotoBottom()
}

// applyBrokerEvent folds one dev-server event into the status-bar state.
// Only the events the bar renders are handled; the rest (output, reload,
// dark_filter) already reach the TUI by other routes or mean nothing here.
func (m *Model) applyBrokerEvent(evt devserver.SSEEvent) {
	switch evt.Type {
	case devserver.EvBuilding:
		m.activate("building " + evt.Data)
		m.restarting = false // a build means the server is live again
	case devserver.EvBuildOK:
		m.deactivate("building " + evt.Data)
	case devserver.EvBuildError:
		// Data is JSON {rule, output}. The rule name has to come out of the
		// payload: clearing every entry instead would blank sibling builds
		// that are still running, and clearing none would leave the failed
		// one spinning forever.
		var payload struct {
			Rule string `json:"rule"`
		}
		if json.Unmarshal([]byte(evt.Data), &payload) == nil && payload.Rule != "" {
			// A compose entry fails through this same event, and its name is
			// its own namespace, so both labels are safe to try.
			m.deactivate("building " + payload.Rule)
			m.deactivate("starting " + payload.Rule)
		}
	case devserver.EvComposeUp:
		m.activate("starting " + evt.Data)
	case devserver.EvComposeOK:
		m.deactivate("starting " + evt.Data)
	case devserver.EvRestarting:
		m.restarting = true
		m.clearTunnel()   // the restarted server comes up with the tunnel off
		m.stripeMode = "" // the restarted server reports its mode again
	case devserver.EvTunnelStart:
		m.activate("tunnel " + evt.Data)
	case devserver.EvTunnelUp:
		m.deactivate("tunnel starting")
		m.tunnelURL = evt.Data
	case devserver.EvTunnelDown:
		m.clearTunnel()
	case devserver.EvStripeMode:
		m.stripeMode = evt.Data
	case devserver.EvMakeStart:
		m.activate("make " + evt.Data)
	case devserver.EvMakeDone:
		// Data is "<target> <exit code>". Concurrent runs are allowed, so
		// only the target that actually finished leaves the list.
		// Split on the last space: the exit code never has one, a target might.
		if i := strings.LastIndex(evt.Data, " "); i >= 0 {
			m.deactivate("make " + evt.Data[:i])
		}
	}
}

// clearTunnel drops the tunnel URL and any in-flight tunnel label.
func (m *Model) clearTunnel() {
	m.tunnelURL = ""
	m.deactivate("tunnel starting")
	m.deactivate("tunnel stopping")
}

// activate adds a work label to the ticker, ignoring a repeat of one that is
// already showing (a rule rebuilt twice before the first finished).
func (m *Model) activate(label string) {
	if slices.Contains(m.active, label) {
		return
	}
	m.active = append(m.active, label)
}

// deactivate removes a work label. Unknown labels are ignored — a finish
// event whose start was dropped (a full subscriber channel can still evict)
// must not corrupt the rest of the list.
func (m *Model) deactivate(label string) {
	if i := slices.Index(m.active, label); i >= 0 {
		m.active = slices.Delete(m.active, i, i+1)
	}
}

// dispatchRun asks the dev server to run `make <target>`. The palette has
// already closed, and the output is not ours to route: the dev server's
// ProcessManager fans it out to this viewport, the browser panel and the
// shared log buffer MCP logs.read serves, all tagged [make:<target>], while
// the status bar reports the run off the event bus. So the only thing we
// wait for is the failure case that produces no exit code.
func (m *Model) dispatchRun(target string) tea.Cmd {
	if m.runMake == nil {
		// Runner not up yet (or a test that doesn't exercise the run path).
		return func() tea.Msg {
			return runFinishedMsg{target: target, msg: "[make:" + target + "] dev server not ready"}
		}
	}

	// The cancel handle is dropped deliberately: nothing in the TUI cancels a
	// make any more, and quitting cancels the runner context this run hangs
	// off, which kills the process group.
	done, _ := m.runMake(target)
	return func() tea.Msg {
		r := <-done
		var exitErr *exec.ExitError
		if r.Err != nil && !errors.As(r.Err, &exitErr) {
			// Failed without an exit status (make missing, spawn error) —
			// no `exited <n>` line will appear, so say why here.
			return runFinishedMsg{target: target, msg: "[make:" + target + "] " + r.Err.Error()}
		}
		return runFinishedMsg{target: target}
	}
}

// printableRune extracts a single printable rune from a tea.KeyPressMsg if
// the key represents a typed character. Control keys, function keys,
// and named keys (esc/enter/etc.) return 0. Used by the command palette to
// append to its query without having to special-case every key string.
func printableRune(msg tea.KeyPressMsg) rune {
	for _, r := range msg.Text {
		if r >= 0x20 && r != 0x7f {
			return r
		}
	}
	return 0
}

// makefileExists reports whether the project-root Makefile is present.
// Cheap stat, called from the hint bar each render. We don't cache —
// stat is microseconds and uncached makes "user added a Makefile mid-
// session" Just Work without restart.
func makefileExists() bool {
	_, err := os.Stat(makefilePath)
	if err == nil {
		return true
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	return false
}

// View implements tea.Model.
func (m *Model) View() tea.View {
	v := tea.NewView(m.render())
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	return v
}

// render builds the frame as a plain string; View wraps it with the
// alt-screen and mouse settings v2 moved from program options to the view.
func (m *Model) render() string {
	if !m.ready {
		return ""
	}

	var b strings.Builder
	b.WriteString(m.statusBar())
	b.WriteString("\n")
	b.WriteString(m.view.View())
	b.WriteString("\n")
	b.WriteString(m.hintBar())

	if m.help.active() {
		return overlay(b.String(), m.helpView(), m.width, m.height)
	}
	if m.palette.active() {
		return overlay(b.String(), m.paletteView(), m.width, m.height)
	}
	return b.String()
}

func (m *Model) helpView() string {
	var lines []string
	lines = append(lines, modalTitle.Render("Keybindings"))
	lines = append(lines, "")

	// Compute the longest key column so the descriptions line up.
	keyW := 0
	for _, e := range helpEntries {
		if w := lipgloss.Width(e.keys); w > keyW {
			keyW = w
		}
	}

	// Modal chrome (border + padding = 4) plus title, leading blank,
	// trailing blank, and "any key closes" footer (4) consume 8 rows
	// regardless of entry count. The remaining rows are the entry budget.
	const fixedChrome = 8
	avail := m.availableModalHeight() - fixedChrome
	budget := len(helpEntries)
	if avail < budget {
		budget = avail
		// Reserve one row of the budget for the "+N more" indicator so
		// the user knows the list was clipped.
		if budget > 1 {
			budget--
		}
	}
	if budget < 1 {
		budget = 1
	}

	shown := 0
	for _, e := range helpEntries {
		if shown >= budget {
			break
		}
		shown++
		if e.keys == "" && e.desc == "" {
			lines = append(lines, "")
			continue
		}
		pad := strings.Repeat(" ", keyW-lipgloss.Width(e.keys))
		lines = append(lines, "  "+modalKey.Render(e.keys)+pad+"   "+modalDim.Render(e.desc))
	}
	if shown < len(helpEntries) {
		lines = append(lines,
			modalDim.Render(fmt.Sprintf("  …+%d more (resize terminal)", len(helpEntries)-shown)))
	}
	lines = append(lines, "")
	lines = append(lines, modalDim.Render("any key closes"))
	return modalStyle.Render(strings.Join(lines, "\n"))
}

// availableModalHeight returns the number of rows a centered modal can
// occupy without overlapping the top status bar (row 0) or the bottom
// hint bar (row m.height-1).
func (m *Model) availableModalHeight() int {
	h := m.height - 2
	if h < 1 {
		return 1
	}
	return h
}

// hammerStyle returns the style for the 🔨 emoji using a fixed priority:
// red errors > yellow dev/mismatch/update > green ok.
func (m *Model) hammerStyle() lipgloss.Style {
	if len(m.errors) > 0 {
		return hammerErr
	}
	switch m.versionStatus {
	case devserver.VersionDev, devserver.VersionMismatch, devserver.VersionUpdate:
		return hammerWarn
	}
	return hammerOK
}

// versionTag returns the right-aligned version indicator and its visible
// width: VER tag on mismatch, "label ➜ latest" on update, plain label
// otherwise (DEV string for dev builds).
func (m *Model) versionTag() (string, int) {
	switch {
	case m.versionStatus == devserver.VersionMismatch && m.versionMsg != "":
		return statusWarn.Render(m.versionMsg), lipgloss.Width(m.versionMsg)
	case m.versionStatus == devserver.VersionUpdate && m.versionMsg != "":
		text := m.versionLabel + " ➜ " + m.versionMsg
		return statusWarn.Render(text), lipgloss.Width(text)
	case m.versionStatus == devserver.VersionDev:
		return statusWarn.Render("DEV"), 3
	default:
		if m.versionLabel != "" {
			return statusVer.Render(m.versionLabel), lipgloss.Width(m.versionLabel)
		}
	}
	return "", 0
}

// barPad renders a run of spaces with the status-bar background. Used
// between segments and to fill the gap to full width — every visible
// space on the bar has to render with the bg style explicitly, otherwise
// the inner segments' ESC[0m terminators leave terminal-default bg in
// the gaps even when the whole string is wrapped in an outer style.
func barPad(n int) string {
	if n <= 0 {
		return ""
	}
	return statusBarStyle.Render(strings.Repeat(" ", n))
}

// fitBarLeft returns a bar's left cluster fitted to exactly width columns:
// padded with pad when short, ANSI-aware truncated when it overflows. The bars
// drop their right cluster when room runs out and pad the left to full width —
// but a left cluster wider than the terminal (a long ERR rule list, proxy URL,
// or search query) would otherwise pad by a negative amount, return untruncated,
// wrap to the next row, and corrupt the whole frame layout.
func fitBarLeft(left string, width int, pad func(int) string) string {
	if w := lipgloss.Width(left); w <= width {
		return left + pad(width-w)
	}
	return lipgloss.NewStyle().MaxWidth(width).Render(left)
}

// hintPad does the same for the hint bar, which uses a slightly
// different foreground default than the status bar.
func hintPad(n int) string {
	if n <= 0 {
		return ""
	}
	return hintBarStyle.Render(strings.Repeat(" ", n))
}

// searchHintBar swaps the regular keybinding row for a search prompt
// while the user is typing or has a query committed. Layout (live
// search updates [k/n] per keystroke; ↩ "done" locks in the query
// for n/N navigation rather than starting the search):
//
//	prompting: /<query>_  [k/n]              ↩ done  esc cancel
//	prompting (no hits): /<query>_  [no matches]    ↩ done  esc cancel
//	active:    /<query>  [k/n]      n next  N prev  f filter  esc clear
//	active filtered: /<query>  [k/n]    n next  N prev  f unfilter  esc clear
//
// Same width-fill rule as the regular hint bar so the bottom row stays
// solid colour edge-to-edge.
func (m *Model) searchHintBar(s *searchState) string {
	var leftContent string
	// Live counter is shown in both stages now — typing recomputes
	// matches per keystroke so the [k/n] indicator updates as the user
	// narrows the query.
	var counter string
	switch {
	case s.query == "":
		counter = ""
	case len(s.matches) == 0:
		counter = "  [no matches]"
	default:
		counter = fmt.Sprintf("  [%d/%d]", s.cursor+1, len(s.matches))
	}
	leftContent = hintPad(1) +
		statusKey.Render("/") +
		statusDim.Render(s.query)
	if s.stage == searchPrompting {
		// Trailing "_" is a faux cursor — minimal, no need to wire a
		// real blinking cursor for v1.
		leftContent += statusKey.Render("_")
	}
	leftContent += statusDim.Render(counter)

	var right string
	if s.stage == searchPrompting {
		right = statusKey.Render("↩") + statusDim.Render(" done  ") +
			statusKey.Render("esc") + statusDim.Render(" cancel")
	} else {
		filterLabel := " filter"
		if s.filtering {
			filterLabel = " unfilter"
		}
		right = statusKey.Render("n") + statusDim.Render(" next  ") +
			statusKey.Render("N") + statusDim.Render(" prev  ") +
			statusKey.Render("f") + statusDim.Render(filterLabel) + statusDim.Render("  ") +
			statusKey.Render("esc") + statusDim.Render(" clear")
	}

	return m.bottomBar(leftContent, right)
}

// selectionHintBar swaps the regular keybinding row for the
// selection-mode prompt while one or more lines are selected. Same
// width-fill rule as the regular hint bar so the bottom row stays
// solid colour edge-to-edge.
//
//	[N selected]                           y copy   esc clear
func (m *Model) selectionHintBar(sel *selectionState) string {
	left := hintPad(1) +
		statusDim.Render(fmt.Sprintf("[%d selected]", sel.count()))
	right := statusKey.Render("y") + statusDim.Render(" copy  ") +
		statusKey.Render("esc") + statusDim.Render(" clear")

	return m.bottomBar(left, right)
}

// activeTabIcon returns the styled icon glyph for the current tab.
func (m *Model) activeTabIcon() string {
	switch {
	case m.viewMode == 0:
		return m.hammerStyle().Render(" 🔨 ")
	case m.viewMode == m.mcpTabIndex():
		return dockerIcon.Render(" 🤖 ")
	default:
		return dockerIcon.Render(" 🐳 ")
	}
}

// activeTabTitle returns the bold title text for the current tab.
func (m *Model) activeTabTitle() string {
	if m.viewMode == 0 {
		return "hamr dev"
	}
	if m.viewMode == m.mcpTabIndex() {
		return "mcp"
	}
	ix := m.viewMode - 1
	if ix < 0 || ix >= len(m.dockerTabs) {
		return "hamr dev"
	}
	return m.dockerTabs[ix]
}

// tabPosition returns "[k/n]" for the active tab, or "" when the hamr tab is
// the only one. Gives the user a hint that Tab cycles when more than one
// buffer exists.
func (m *Model) tabPosition() string {
	if m.tabCount() <= 1 {
		return ""
	}
	return fmt.Sprintf("[%d/%d]", m.viewMode+1, m.tabCount())
}

// mcpIndicator renders the MCP gateway state: off (dim), on with its
// exposed-tool count (green), or on-but-zero-tools (flagged, since that means
// the access map exposes nothing).
func (m *Model) mcpIndicator() string {
	if !m.mcpEnabled {
		return statusKey.Render("MCP") + statusDim.Render(" off")
	}
	if m.mcpTools == 0 {
		return statusKey.Render("MCP") + statusErr.Render(" on/0 tools")
	}
	return statusKey.Render("MCP") + statusOK.Render(fmt.Sprintf(" on/%d", m.mcpTools))
}

// The status bar's system indicator is a one-slot ticker: what the dev server
// is doing right now, or OK when it is idle and healthy. Everything it shows
// comes off the event bus, so a build, a compose start or a make triggered
// from the browser or an MCP agent lights it up the same as a hotkey does.
//
// busy reports whether the status bar has work in flight — the states that
// animate. Errors and idle are steady: a stuck error would otherwise keep the
// tick chain repainting at 10Hz forever with nothing to show for it.
func (m *Model) busy() bool {
	return m.restarting || len(m.active) > 0
}

// spinIfBusy starts the tick chain if work just began and nothing is already
// driving it. Returns nil when idle or already spinning.
func (m *Model) spinIfBusy() tea.Cmd {
	if !m.busy() || m.spinning {
		return nil
	}
	m.spinning = true
	return spinTick()
}

// spinnerFrame is the current braille frame for the busy states.
func (m *Model) spinnerFrame() string {
	return spinFrames[m.spinFrame%len(spinFrames)]
}

// Ticker geometry. statusMaxWidth caps the marquee on a wide terminal so it
// can't crowd out the proxy URL and MCP indicator that follow it in the bar;
// tickerSep separates items and also provides the visual gap when the strip
// wraps around; tickerCellTicks is how many spinner frames pass per cell of
// travel — 2 frames at 100ms each gives 5 cells/sec, fast enough to read as
// motion and slow enough to actually read.
const (
	statusMaxWidth  = 32
	statusMinWidth  = 10
	tickerSep       = "  •  "
	tickerCellTicks = 2
)

// statusWidth is the marquee window, scaled to the terminal so a narrow
// tmux pane doesn't hand the whole bar to the status slot.
func (m *Model) statusWidth() int {
	if m.width <= 0 {
		return statusMaxWidth
	}
	return max(min(statusMaxWidth, m.width/3), statusMinWidth)
}

// marquee renders items as a stock-ticker strip inside a fixed-width window.
// Items that fit are left alone — nothing scrolls unless it has to. Once they
// overflow, the strip runs right-to-left and wraps around seamlessly, offset
// driven by the same spinner counter so there is only ever one timer.
//
// ponytail: indexes by rune, not grapheme cluster, so a rule or compose entry
// named with a double-width or combining character will wobble by a cell.
// Swap in a width-aware slicer if anyone ever hits it.
func marquee(items []string, width, offset int) string {
	if len(items) == 0 || width <= 0 {
		return ""
	}
	content := strings.Join(items, tickerSep)
	if lipgloss.Width(content) <= width {
		return content
	}
	strip := []rune(content + tickerSep)
	off := offset % len(strip)
	out := make([]rune, width)
	for i := range out {
		out[i] = strip[(off+i)%len(strip)]
	}
	return string(out)
}

// systemStatus is the status bar's one answer to "what is hamr dev doing?".
//
// A restart outranks everything: the server is unwinding, so whatever it was
// working on is already gone. Otherwise every piece of work in flight becomes
// a ticker item, each carrying the spinner, and errors join as a final item so
// a stuck failure can't hide a running build the way a priority chain did:
//
//	● OK                                    idle
//	⠙ building site                         one thing, sitting still
//	⠙ building site  •  ⠙ make db-refresh   several, scrolling
//	ERR: site                               idle but broken
//
// Errors also turn the whole strip red. Styling per item would mean slicing
// ANSI sequences mid-escape as the window moves; one style per frame is the
// honest colour anyway, since something being broken outranks something being
// slow.
func (m *Model) systemStatus() string {
	if m.restarting {
		return statusWarn.Render(m.spinnerFrame() + " restarting")
	}
	if len(m.active) == 0 && len(m.errors) == 0 {
		return statusOK.Render("● OK")
	}

	items := make([]string, 0, len(m.active)+1)
	for _, label := range m.active {
		items = append(items, m.spinnerFrame()+" "+label)
	}
	style := statusWarn
	if len(m.errors) > 0 {
		// No spinner: an error is a state, not work in progress.
		items = append(items, "ERR: "+strings.Join(m.errors, ", "))
		style = statusErr
	}
	return style.Render(marquee(items, m.statusWidth(), m.spinFrame/tickerCellTicks))
}

func (m *Model) statusBar() string {
	if m.width <= 0 {
		return ""
	}

	parts := []string{
		m.activeTabIcon(),
		statusKey.Render(m.activeTabTitle()),
	}
	if pos := m.tabPosition(); pos != "" {
		parts = append(parts, barPad(2), statusDim.Render(pos))
	}
	// Proxy URL follows the tab label so it's always visible — particularly
	// useful when [dev].port_walk shifted the listener off the configured
	// default. A running tunnel's public URL takes the slot — it's what `o`
	// opens. The system status lives bottom-right in the hint bar.
	if m.tunnelURL != "" {
		parts = append(parts, barPad(2), statusLabel.Render("•"), barPad(2), statusOK.Render(m.tunnelURL))
	} else if m.proxyURL != "" {
		parts = append(parts, barPad(2), statusLabel.Render("•"), barPad(2), statusDim.Render(m.proxyURL))
	}
	if m.mcpKnown {
		parts = append(parts, barPad(2), statusLabel.Render("•"), barPad(2), m.mcpIndicator())
	}
	if m.stripeMode != "" {
		mode := m.stripeMode
		if mode == "switching" {
			mode = "switching…"
		}
		parts = append(parts, barPad(2), statusLabel.Render("•"), barPad(2), statusDim.Render("stripe: "+mode))
	}
	left := strings.Join(parts, "")

	right, rightW := m.versionTag()
	// Trailing space inside the right tag region keeps the version label
	// off the very last column.
	if right != "" {
		right += barPad(1)
		rightW++
	}

	leftW := lipgloss.Width(left)
	gap := m.width - leftW - rightW
	if gap < 1 {
		// Not enough room for the right tag — drop it and fit the left
		// cluster to the full width (truncating if it overflows on its own).
		return fitBarLeft(left, m.width, barPad)
	}
	return left + barPad(gap) + right
}

func (m *Model) hintBar() string {
	if m.width <= 0 {
		return ""
	}
	// Priority: search-prompting must win because every key is the
	// query; then selection (its `y`/`esc` keys would otherwise be
	// invisible); then ordinary search-active; then the default row.
	s := m.activeSearch()
	if s.prompting() {
		return m.searchHintBar(s)
	}
	if sel := m.activeSelection(); sel.hasAny() {
		return m.selectionHintBar(sel)
	}
	if s.active() {
		return m.searchHintBar(s)
	}
	left := []string{
		statusKey.Render("r") + statusDim.Render(" rebuild"),
		statusKey.Render("o") + statusDim.Render(" open"),
	}
	if makefileExists() {
		left = append(left, statusKey.Render("m")+statusDim.Render(" make"))
	}
	left = append(left,
		statusKey.Render(":")+statusDim.Render(" commands"),
		statusKey.Render("/")+statusDim.Render(" search"),
		statusKey.Render("?")+statusDim.Render(" help"),
		statusKey.Render("q")+statusDim.Render(" quit"),
	)

	// Explicitly bg-styled separators so the bar reads as a single
	// unbroken block of colour; same reasoning as barPad.
	return m.bottomBar(hintPad(1)+strings.Join(left, hintPad(2)), "")
}

// bottomBar lays out the hint row: left hints, optional right hints, and the
// system status pinned to the far right. The status is what the developer
// must not miss (a failing build), so when room runs out the right hints go
// first, then the left hints truncate — never the status.
//
//	r rebuild  R restart  …  ? help            n next  N prev    ⠙ building site
func (m *Model) bottomBar(left, right string) string {
	status := m.systemStatus()
	const trail, statusGap = 1, 2
	avail := m.width - lipgloss.Width(status) - statusGap - trail
	if avail < 1 {
		return fitBarLeft(status, m.width, hintPad)
	}
	if right != "" {
		if gap := avail - lipgloss.Width(left) - lipgloss.Width(right); gap >= 1 {
			return left + hintPad(gap) + right + hintPad(statusGap) + status + hintPad(trail)
		}
	}
	return fitBarLeft(left, avail, hintPad) + hintPad(statusGap) + status + hintPad(trail)
}

// paletteView renders the command palette: prompt at top, list of matches
// below with the cursor row highlighted and each entry's hotkey dimmed at the
// right. Limited to a sane height so very large Makefiles don't push the modal
// past the viewport. Confirming an entry closes the palette immediately, so
// nothing renders while make runs.
func (m *Model) paletteView() string {
	// Modal chrome (border + padding = 4) plus title, two blanks,
	// prompt, blank, hint (6) consume 10 rows. Reserve one more for the
	// "...showing X of Y" indicator that appears when truncated, so the
	// modal still fits even when the list overflows.
	const fixedChrome = 11
	// Fixed floor so the modal doesn't jitter in width as the query
	// narrows the list; grows only for a longer name or key.
	const minNameW = 28
	maxRows := max(min(m.availableModalHeight()-fixedChrome, 12), 1)
	filtered := m.palette.filtered()

	// Width comes from every entry, not just the visible ones.
	nameW, keyW := minNameW, 0
	for _, e := range m.palette.entries {
		nameW = max(nameW, lipgloss.Width(e.name))
		keyW = max(keyW, lipgloss.Width(e.key))
	}

	// Clamp to the terminal: modal chrome (border 2 + padding 4), the 2-col
	// cursor gutter and the 2-col gap before the key column.
	if m.width > 0 {
		nameW = max(min(nameW, m.width-6-2-2-keyW), 1)
	}
	// Prompt: "› " (2) + query + "_" (1) must fit the same inner width.
	query := m.palette.query
	if m.width > 0 {
		query = lipgloss.NewStyle().MaxWidth(max(m.width-6-3, 1)).Render(query)
	}
	prompt := modalKey.Render("›") + " " + modalDim.Render(query) + modalKey.Render("_")

	lines := []string{
		modalTitle.Render("Commands"),
		"",
		prompt,
		"",
	}

	if len(filtered) == 0 {
		lines = append(lines, modalDim.Render("  no matches"))
	} else {
		// Slide the visible window so the cursor stays in view.
		start := 0
		if m.palette.cursor >= maxRows {
			start = m.palette.cursor - maxRows + 1
		}
		end := min(start+maxRows, len(filtered))
		for i := start; i < end; i++ {
			e := filtered[i]
			name := lipgloss.NewStyle().MaxWidth(nameW).Render(e.name)
			pad := strings.Repeat(" ", max(nameW-lipgloss.Width(name), 0))
			// The key sits right-aligned in its column, after a gap.
			keyCol := modalDim.Render(strings.Repeat(" ", keyW-lipgloss.Width(e.key)) + e.key)
			row := "  " + name + pad + "  " + keyCol
			if i == m.palette.cursor {
				row = modalKey.Render("› ") + searchCurrent.Render(name) + pad + "  " + keyCol
			}
			lines = append(lines, row)
		}
		if len(filtered) > maxRows {
			lines = append(lines,
				modalDim.Render(fmt.Sprintf("  …showing %d of %d", end-start, len(filtered))))
		}
	}

	lines = append(lines, "")
	lines = append(lines,
		modalKey.Render("↑/↓")+modalDim.Render(" move  ")+
			modalKey.Render("↩")+modalDim.Render(" run  ")+
			modalKey.Render("esc")+modalDim.Render(" cancel"))
	return modalStyle.Render(strings.Join(lines, "\n"))
}

// overlay places the modal in the centre of the base view by replacing
// lines underneath it. Bubbletea has no native compositor, so this is the
// pragmatic approach for a single modal at a time.
func overlay(base, modal string, width, height int) string {
	if modal == "" {
		return base
	}
	baseLines := strings.Split(base, "\n")
	modalLines := strings.Split(modal, "\n")

	// Pad base to the full screen height so positioning math is stable.
	for len(baseLines) < height {
		baseLines = append(baseLines, "")
	}

	mh := len(modalLines)
	mw := lipgloss.Width(modal)
	startY := max(
		// Never overlap the top status bar (row 0) or the bottom hint bar
		// (row height-1). Modal renderers size themselves to fit between
		// these two rows; this is a defensive clamp for edge cases like a
		// very tiny terminal where even a minimum modal would overflow.
		(height-mh)/2, 1)
	startX := max((width-mw)/2, 0)

	for i, line := range modalLines {
		row := startY + i
		if row >= len(baseLines)-1 {
			break
		}
		baseLines[row] = spliceLine(baseLines[row], line, startX, width)
	}
	return strings.Join(baseLines, "\n")
}

// spliceLine returns base with modal drawn at column x: base content left
// and right of the modal is preserved, the result is exactly width cells.
// Cells lost to a wide rune cut at a boundary are padded with spaces.
func spliceLine(base, modal string, x, width int) string {
	const reset = "\x1b[0m"
	mw := lipgloss.Width(modal)
	left := ansi.Truncate(base, x, "")
	left += strings.Repeat(" ", max(x-lipgloss.Width(left), 0))
	rw := max(width-x-mw, 0)
	right := ""
	if rw > 0 {
		right = ansi.Truncate(ansi.Cut(base, x+mw, x+mw+rw), rw, "")
		right += strings.Repeat(" ", max(rw-lipgloss.Width(right), 0))
	}
	return left + reset + modal + reset + right
}
