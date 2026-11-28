// Package tui implements the bubbletea-based dev runtime that backs
// `hamr dev`. The headless dev runner lives in internal/devserver; this
// package owns the screen and adapts hotkeys, log output, and status
// updates between the two.
package tui

import (
	"image/color"

	"charm.land/lipgloss/v2"
)

var (
	// Theme-dependent colours and the styles built from them; (re)assigned
	// by applyPalette, which runs at init (dark) and again once the terminal
	// reports its background.
	colorDim, colorAccent, statusBarFG, statusBarBG color.Color

	statusOK, statusErr, statusWarn, hammerOK, hammerWarn, hammerErr, dockerIcon lipgloss.Style

	statusBarStyle, statusDim, statusKey, statusLabel, statusVer lipgloss.Style
	hintBarStyle, modalStyle, modalTitle, modalDim, modalKey     lipgloss.Style

	colorOK   = lipgloss.Color("#3fb950")
	colorWarn = lipgloss.Color("#d29922")
	colorErr  = lipgloss.Color("#f85149")

	// Search highlights — yellow-on-black for ordinary matches, with a
	// brighter "current" style so n/N visibly moves the focused hit.
	searchHighlight = lipgloss.NewStyle().
			Background(lipgloss.Color("#d29922")).
			Foreground(lipgloss.Color("#000000"))
	searchCurrent = lipgloss.NewStyle().
			Background(lipgloss.Color("#f0883e")).
			Foreground(lipgloss.Color("#000000")).
			Bold(true)

	// No MarginBottom: every modal renders an explicit blank line after the
	// title, and that explicit blank is what the modals' fixedChrome budgets
	// count. A MarginBottom(1) here would add a second, uncounted row, pushing
	// the modal one row taller than budgeted so its bottom border is cropped at
	// tight terminal heights.

	// Modal-internal counterparts to statusDim/statusKey. They drop the
	// status-bar background so dim hints inside modals don't render as a
	// dark block against the modal's transparent body.
)

func init() { applyPalette(true) }

// applyPalette (re)builds every theme-dependent colour and style. The dev TUI
// is single-instance, so package-level mutation is safe; it is only called
// from init and from Model.Update (the bubbletea loop goroutine).
func applyPalette(isDark bool) {
	ld := lipgloss.LightDark(isDark)
	// Light values keep >= 4.5:1 contrast on the light status bar
	// (#f0f2f5): dim 5.1, accent 4.6. Dark values on #161b22: 4.9, 6.9.
	colorDim = ld(lipgloss.Color("#666666"), lipgloss.Color("#888888"))
	colorAccent = ld(lipgloss.Color("#0969da"), lipgloss.Color("#58a6ff"))
	statusBarFG = ld(lipgloss.Color("#000000"), lipgloss.Color("#c9d1d9"))
	statusBarBG = ld(lipgloss.Color("#f0f2f5"), lipgloss.Color("#161b22"))
	barOK := ld(lipgloss.Color("#1a7f37"), colorOK)
	barWarn := ld(lipgloss.Color("#805300"), colorWarn)
	barErr := ld(lipgloss.Color("#cf222e"), colorErr)
	// Docker tab decoration: cyan whale, distinct from the hamr accent
	// blue so the active-tab indicator is unambiguous at a glance.
	barDocker := ld(lipgloss.Color("#0a6e94"), lipgloss.Color("#0db7ed"))

	statusOK = lipgloss.NewStyle().Background(statusBarBG).Foreground(barOK).Bold(true)
	statusErr = lipgloss.NewStyle().Background(statusBarBG).Foreground(barErr).Bold(true)
	statusWarn = lipgloss.NewStyle().Background(statusBarBG).Foreground(barWarn).Bold(true)
	// Hammer emoji: foreground tints it to match the worst current state.
	hammerOK = lipgloss.NewStyle().Background(statusBarBG).Foreground(barOK)
	hammerWarn = lipgloss.NewStyle().Background(statusBarBG).Foreground(barWarn)
	hammerErr = lipgloss.NewStyle().Background(statusBarBG).Foreground(barErr)
	dockerIcon = lipgloss.NewStyle().Background(statusBarBG).Foreground(barDocker)

	statusBarStyle = lipgloss.NewStyle().Background(statusBarBG).Foreground(statusBarFG)
	// Inner styles inherit the bar background so foreground-only overrides
	// don't punch a hole in the bar's fill.
	statusDim = lipgloss.NewStyle().Background(statusBarBG).Foreground(colorDim)
	statusKey = lipgloss.NewStyle().Background(statusBarBG).Foreground(colorAccent).Bold(true)
	statusLabel = lipgloss.NewStyle().Background(statusBarBG).Foreground(colorDim)
	statusVer = lipgloss.NewStyle().Background(statusBarBG).Foreground(colorDim)
	hintBarStyle = lipgloss.NewStyle().Background(statusBarBG).Foreground(colorDim)

	modalStyle = lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(colorAccent).
		Padding(1, 2)
	// No MarginBottom: every modal renders an explicit blank line after the
	// title, and that explicit blank is what the modals' fixedChrome budgets
	// count. A MarginBottom(1) here would add a second, uncounted row, pushing
	// the modal one row taller than budgeted so its bottom border is cropped at
	// tight terminal heights.
	modalTitle = lipgloss.NewStyle().Foreground(colorAccent).Bold(true)
	// Modal-internal counterparts to statusDim/statusKey. They drop the
	// status-bar background so dim hints inside modals don't render as a
	// dark block against the modal's transparent body.
	modalDim = lipgloss.NewStyle().Foreground(colorDim)
	modalKey = lipgloss.NewStyle().Foreground(colorAccent).Bold(true)
}
