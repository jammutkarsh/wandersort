package tui

import (
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// SettingRow is one line of the settings list: what it is, its value, and how to change it.
type SettingRow struct {
	// Edit builds the one-step form that changes this setting, over a fresh
	// copy of the settings, and the save that writes them. nil: shown, fixed.
	Edit         func() ([]*Field, func() error)
	Label, Value string
}

// SettingsSavedMsg tells the shell a setting was saved; the shell sends it
// back when one it asked about is.
type SettingsSavedMsg struct{}

// SettingsFailedMsg tells the settings list its last save did not land.
type SettingsFailedMsg struct{ Err error }

type settingsEditDoneMsg struct{ leave Leave }

// SettingsModel lists a library's settings; enter changes one, and the list comes back updated.
type SettingsModel struct {
	err      error
	rows     func() []SettingRow
	edit     *FormModel
	ask      *Ask // a full-screen question about the last save
	note     string
	list     []SettingRow
	cursor   int
	w, h     int
	saved    bool
	showKeys bool
}

var settingsKeys = []KeyGroup{
	{"Settings", []KeyLine{
		{"↑ ↓", "move"},
		{"enter", "change the setting"},
		{"esc", "done"},
		{"ctrl+c", "quit"},
	}},
}

// NewSettingsModel lists rows(), re-read after every save, with note under the list.
func NewSettingsModel(rows func() []SettingRow, note string) SettingsModel {
	m := SettingsModel{rows: rows, note: note, list: rows()}
	m.cursor = m.firstEditable()
	return m
}

func (m SettingsModel) firstEditable() int {
	for i, r := range m.list {
		if r.Edit != nil {
			return i
		}
	}
	return 0
}

func (m SettingsModel) Busy() bool { return false }

// Nested reports a question, a setting open for editing or the key list up.
func (m SettingsModel) Nested() bool { return m.ask != nil || m.edit != nil || m.showKeys }

func (m SettingsModel) Init() tea.Cmd { return nil }

func (m SettingsModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
	case SettingsFailedMsg:
		m.err, m.saved = msg.Err, false
		return m, nil
	case AskMsg:
		m.ask, m.saved = &msg.Ask, false
		m.list = m.rows() // nothing is saved until the answer
		return m, nil
	case SettingsSavedMsg:
		m.err, m.saved = nil, true
		m.list = m.rows()
		return m, nil
	case settingsEditDoneMsg:
		m.edit = nil
		switch {
		case msg.leave.Quit:
			return m, Left(Leave{Quit: true})
		case msg.leave.Err != nil:
			m.err = msg.leave.Err
		case !msg.leave.Aborted:
			m.err, m.saved = nil, true
			m.list = m.rows()
			return m, func() tea.Msg { return SettingsSavedMsg{} }
		}
		return m, nil
	}
	if k, ok := msg.(tea.KeyMsg); ok && m.ask != nil {
		done, cmd := m.ask.Key(k)
		if done {
			m.ask = nil
		}
		return m, cmd
	}
	if m.edit != nil {
		next, cmd := m.edit.Update(msg)
		f := next.(FormModel)
		m.edit = &f
		return m, cmd
	}
	if k, ok := msg.(tea.KeyMsg); ok {
		return m.handleKey(k)
	}
	return m, nil
}

func (m SettingsModel) handleKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.showKeys {
		m.showKeys = false
		return m, nil
	}
	m.saved = false
	switch k.String() {
	case "?":
		m.showKeys = true
	case "ctrl+c":
		return m, Left(Leave{Quit: true})
	case "esc":
		return m, Left(Leave{Aborted: true}) // every change was saved as it was made
	case "up":
		for i := m.cursor - 1; i >= 0; i-- {
			if m.list[i].Edit != nil {
				m.cursor = i
				break
			}
		}
	case "down":
		for i := m.cursor + 1; i < len(m.list); i++ {
			if m.list[i].Edit != nil {
				m.cursor = i
				break
			}
		}
	case "enter":
		r := m.list[m.cursor]
		if r.Edit == nil {
			return m, nil
		}
		fields, save := r.Edit()
		f := NewFormModel(fields, save)
		f.Heading = "Settings › " + r.Label
		f.Then = func(l Leave) tea.Cmd { return func() tea.Msg { return settingsEditDoneMsg{l} } }
		f.EscSaves = true
		sized, _ := f.Update(tea.WindowSizeMsg{Width: m.w, Height: m.h})
		f = sized.(FormModel)
		m.edit = &f
		return m, f.Init()
	}
	return m, nil
}

func (m SettingsModel) View() string {
	if m.ask != nil {
		return m.ask.View(m.w, m.h)
	}
	if m.edit != nil {
		return m.edit.View()
	}
	labelW := 0
	for _, r := range m.list {
		labelW = max(labelW, len(r.Label))
	}
	var b strings.Builder
	b.WriteString("\n" + row(Text.Bold(true).Render("Settings for this library"), "", m.w) + "\n\n")
	for i, r := range m.list {
		label := r.Label + strings.Repeat(" ", labelW-len(r.Label)+3)
		right := ""
		if r.Edit == nil {
			right = FaintTxt.Render("can't change")
		}
		// a long value (a library's path) loses its middle, so its name stays
		const indent, pillPad, gap = 2, 2, 2
		value := r.Value
		if m.w > 0 {
			value = truncateMiddle(value, m.w-indent-len(label)-pillPad-ansi.StringWidth(right)-gap)
		}
		left := "  " + DimText.Render(label) + Text.Render(value)
		if i == m.cursor {
			// only the part Enter changes is boxed; its text stays in the value's column
			left = "  " + DimText.Render(strings.TrimSuffix(label, " ")) + Pill(value)
		}
		line := row(left, right, m.w)
		if r.Edit != nil {
			line = Clickable(line, append(MoveKeys(m.cursor, i), "enter")...)
		}
		b.WriteString(line + "\n")
	}
	b.WriteString("\n")
	switch {
	case m.err != nil:
		b.WriteString(errorLines(Bad.Render("✗ ")+Text.Render(ErrorText(m.err)), m.w) + "\n")
	case m.saved:
		b.WriteString(row(OK.Render("✓ ")+Text.Render("Saved. Files not copied yet now follow it."), "", m.w) + "\n")
	case m.note != "":
		b.WriteString(errorLines(FaintTxt.Render(m.note), m.w) + "\n")
	}
	footer := Footer(KeyHint("↑↓", "move")+"   "+KeyHint("enter", "change")+"   "+KeyHint("esc", "done")+"   "+MoreKeys(), m.w)
	view := Screen(b.String(), footer, m.h)
	if m.showKeys {
		return KeyHelp(view, settingsKeys, m.w, m.h)
	}
	return view
}
