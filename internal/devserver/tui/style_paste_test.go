package tui

import (
	"image/color"
	"testing"

	tea "charm.land/bubbletea/v2"
)

func TestBackgroundColorMsgSwitchesPalette(t *testing.T) {
	t.Cleanup(func() { applyPalette(true) })
	m := NewModel(NewHotkeySource())

	applyPalette(true)
	darkAccent := colorAccent
	m.Update(tea.BackgroundColorMsg{Color: lightBG})
	if colorAccent == darkAccent {
		t.Fatal("palette did not change for a light background")
	}
	lightAccent := colorAccent
	m.Update(tea.BackgroundColorMsg{Color: darkBG})
	if colorAccent != darkAccent || colorAccent == lightAccent {
		t.Fatal("palette did not return to dark")
	}
}

func TestPasteIntoSearchPrompt(t *testing.T) {
	m := NewModel(NewHotkeySource())
	m.activeSearch().open()
	m.Update(tea.PasteMsg{Content: "foo\nba\tr"})
	if got := m.activeSearch().query; got != "foobar" {
		t.Fatalf("query = %q", got)
	}
}

func TestPasteIntoPalette(t *testing.T) {
	withMakefile(t, "build")
	m := NewModel(NewHotkeySource())
	m.handleKey(keyMsg(":"))
	m.Update(tea.PasteMsg{Content: "reb\nuild"})
	if got := m.palette.query; got != "rebuild" {
		t.Fatalf("query = %q", got)
	}
}

func TestPasteIgnoredWhenIdle(t *testing.T) {
	m := NewModel(NewHotkeySource())
	m.Update(tea.PasteMsg{Content: "x"})
	if m.activeSearch().active() || m.palette.active() {
		t.Fatal("paste opened a prompt")
	}
}

var (
	lightBG = color.White
	darkBG  = color.Black
)
