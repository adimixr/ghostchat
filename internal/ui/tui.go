package ui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"ghostchat/internal/identity"
	"ghostchat/internal/node"
)

const (
	sidebarWidth = 30
	quitWindow   = 3 * time.Second
	tipsAfter    = 75 * time.Second
)

var (
	cAccent = lipgloss.Color("#9D7CFF")
	cDim    = lipgloss.Color("#8A8A9E")
	cOK     = lipgloss.Color("#4CC38A")
	cWarn   = lipgloss.Color("#E5B454")
	cBad    = lipgloss.Color("#E5676B")
	cRelay  = lipgloss.Color("#6CB6FF")
	cLoRa   = lipgloss.Color("#F78FB3")
	cBar    = lipgloss.Color("#3B2F63")

	sBar     = lipgloss.NewStyle().Foreground(lipgloss.Color("#FFFFFF")).Background(cBar)
	sDim     = lipgloss.NewStyle().Foreground(cDim)
	sNick    = lipgloss.NewStyle().Bold(true).Foreground(cAccent)
	sMe      = lipgloss.NewStyle().Bold(true).Foreground(cOK)
	sSystem  = lipgloss.NewStyle().Foreground(cDim).Italic(true)
	sSidebar = lipgloss.NewStyle().BorderStyle(lipgloss.NormalBorder()).BorderLeft(true).BorderForeground(cDim).PaddingLeft(1)
	sTitle   = lipgloss.NewStyle().Bold(true).Foreground(cAccent)
	sPanel   = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(cAccent).Padding(0, 1)
	sKey     = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#FFFFFF"))
)

func transportColor(t node.Transport) lipgloss.Color {
	switch t {
	case node.TDirect:
		return cOK
	case node.TLAN:
		return cWarn
	case node.TRelay:
		return cRelay
	case node.TLoRa:
		return cLoRa
	}
	return cDim
}

type changedMsg struct{}
type tickMsg struct{}

type model struct {
	n         *node.Node
	opts      Options
	started   time.Time
	vp        viewport.Model
	in        textinput.Model
	w, h      int
	lines     []node.Line
	peers     []node.PeerInfo
	st        node.Status
	sidebar   bool
	quitArmed time.Time
}

// RunTUI runs the full-screen interface until the user leaves.
func RunTUI(ctx context.Context, n *node.Node, opts Options) error {
	_, err := tea.NewProgram(newModel(n, opts), tea.WithAltScreen(), tea.WithContext(ctx)).Run()
	if errors.Is(err, tea.ErrProgramKilled) || errors.Is(err, context.Canceled) {
		return nil // Ctrl+C or SIGTERM: a normal way to leave
	}
	return err
}

func newModel(n *node.Node, opts Options) *model {
	in := textinput.New()
	in.Placeholder = "Type a message and press Enter  (/help for more)"
	in.Prompt = "› "
	in.CharLimit = 4000
	in.Focus()

	vp := viewport.New(80, 20)
	vp.KeyMap = viewport.KeyMap{
		PageUp:   key.NewBinding(key.WithKeys("pgup")),
		PageDown: key.NewBinding(key.WithKeys("pgdown")),
		Up:       key.NewBinding(key.WithKeys("up")),
		Down:     key.NewBinding(key.WithKeys("down")),
	}
	m := &model{n: n, opts: opts, started: time.Now(), vp: vp, in: in, sidebar: true}
	m.refresh()
	return m
}

func (m *model) Init() tea.Cmd {
	return tea.Batch(textinput.Blink, m.waitChanged(), tick(),
		tea.SetWindowTitle("GhostChat · "+m.st.Room))
}

func (m *model) waitChanged() tea.Cmd {
	ch := m.n.Changed()
	return func() tea.Msg { <-ch; return changedMsg{} }
}

func tick() tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return tickMsg{} })
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		m.layout()
	case changedMsg:
		m.refresh()
		cmds = append(cmds, m.waitChanged())
	case tickMsg:
		m.refresh()
		cmds = append(cmds, tick())
	case tea.KeyMsg:
		switch msg.String() {
		case "ctrl+c":
			// Leaving erases the chat, so ask for a second press.
			if time.Since(m.quitArmed) < quitWindow {
				return m, tea.Quit
			}
			m.quitArmed = time.Now()
			return m, nil
		case "esc":
			m.in.Reset()
			return m, nil
		case "tab":
			m.sidebar = !m.sidebar
			m.layout()
			return m, nil
		case "enter":
			text := strings.TrimSpace(m.in.Value())
			m.in.Reset()
			if text == "" {
				return m, nil
			}
			if strings.HasPrefix(text, "/") {
				out, quit := runCommand(m.n, text)
				if quit {
					return m, tea.Quit
				}
				for _, l := range out {
					m.n.Notice(l)
				}
				return m, nil
			}
			if _, err := m.n.Send(text); err != nil {
				m.n.Notice("Not sent: " + err.Error())
			}
			m.vp.GotoBottom()
			return m, nil
		}
	}
	var cmd tea.Cmd
	m.in, cmd = m.in.Update(msg)
	cmds = append(cmds, cmd)
	m.vp, cmd = m.vp.Update(msg)
	cmds = append(cmds, cmd)
	return m, tea.Batch(cmds...)
}

func (m *model) showSidebar() bool { return m.sidebar && m.w >= 70 }

func (m *model) layout() {
	if m.w == 0 {
		return
	}
	chatW := m.w
	if m.showSidebar() {
		chatW = m.w - sidebarWidth - 2
	}
	atBottom := m.vp.AtBottom() || m.vp.Width == 0
	m.vp.Width = chatW
	m.vp.Height = max(3, m.h-4) // top bar, rule, input, key hints
	m.in.Width = m.w - 4
	m.render()
	if atBottom {
		m.vp.GotoBottom()
	}
}

func (m *model) refresh() {
	atBottom := m.vp.AtBottom()
	m.lines = m.n.History()
	m.peers = m.n.Peers()
	m.st = m.n.Status()
	m.render()
	if atBottom {
		m.vp.GotoBottom()
	}
}

// ---------------------------------------------------------------- chat pane

func (m *model) render() {
	w := m.vp.Width
	if w <= 0 {
		return
	}
	var parts []string
	if len(m.peers) == 0 {
		parts = append(parts, m.waitingPanel(w), "")
	}
	dupNick := m.duplicateNicks()
	for _, l := range m.lines {
		parts = append(parts, m.renderLine(l, w, dupNick))
	}
	m.vp.SetContent(strings.Join(parts, "\n"))
}

// waitingPanel explains what to do while nobody else is in the room.
func (m *model) waitingPanel(w int) string {
	// Wide enough for the invite on one line, so it can be copied in one go.
	invite := m.n.Invite()
	width := min(w, max(56, lipgloss.Width(invite)+8)) // border 2, padding 2, indent 2, slack 2
	content := width - 4
	var b strings.Builder
	if m.opts.Creator {
		b.WriteString(sTitle.Render("Waiting for others to join…") + "\n\n")
		b.WriteString("Send your friends these two things:\n\n")
		b.WriteString("1. This invite:\n")
		// If it must wrap, break at the edge rather than at the dash in the
		// room name, which would look like two separate things.
		for _, l := range strings.Split(ansi.Hardwrap(invite, content-2, true), "\n") {
			b.WriteString("  " + sKey.Render(l) + "\n")
		}
		b.WriteString("2. The room's passphrase, in a different app.\n\n")
		b.WriteString(sDim.Render("They open GhostChat, choose “2  Join a room”") + "\n")
		b.WriteString(sDim.Render("and paste both. /invite copies the invite again."))
	} else {
		b.WriteString(sTitle.Render("Looking for the others in #"+m.st.Room+"…") + "\n\n")
		b.WriteString("Same Wi-Fi: a few seconds.\n")
		b.WriteString("Over the internet: the first connection can\ntake up to 2 minutes.\n\n")
		b.WriteString(sDim.Render("You can already type. Messages wait here and\nare delivered as soon as someone connects."))
	}
	if time.Since(m.started) > tipsAfter {
		b.WriteString("\n\n" + lipgloss.NewStyle().Foreground(cWarn).Bold(true).Render("Still nobody? Check that:") + "\n")
		b.WriteString("  • the other person has GhostChat open\n")
		b.WriteString("  • you both used the same invite and passphrase\n")
		if m.st.LANOnly {
			b.WriteString("  • you are both on the same Wi-Fi or hotspot\n")
		} else if !m.st.Online {
			b.WriteString("  • this computer is connected to the internet\n")
		}
		b.WriteString("  • Windows Firewall allowed GhostChat (if it asked)")
	}
	return sPanel.Width(width - 2).Render(b.String())
}

func (m *model) duplicateNicks() map[string]bool {
	count := map[string]int{m.st.Nick: 1}
	for _, p := range m.peers {
		count[p.Nick]++
	}
	dup := map[string]bool{}
	for nick, c := range count {
		if c > 1 {
			dup[nick] = true
		}
	}
	return dup
}

func (m *model) renderLine(l node.Line, w int, dupNick map[string]bool) string {
	ts := sDim.Render(l.TS.Format("15:04"))
	if l.System {
		prefix := ts + " " + sSystem.Render("·") + " "
		body := sSystem.Width(max(10, w-lipgloss.Width(prefix))).Render(l.Body)
		return lipgloss.JoinHorizontal(lipgloss.Top, prefix, body)
	}
	var who, tail string
	if l.Mine {
		who = sMe.Render("you")
		st := delivery(l)
		c := cOK
		if !strings.HasPrefix(st, "✓") {
			c = cWarn
		}
		tail = "  " + lipgloss.NewStyle().Foreground(c).Render(st)
	} else {
		who = sNick.Render(l.Nick)
		// Show the key fingerprint only when two people share a name, so
		// nobody can pass as someone else.
		if dupNick[l.Nick] {
			who += sDim.Render("·" + identity.Short(l.From))
		}
		if l.Via == node.TLoRa {
			tail = "  " + lipgloss.NewStyle().Foreground(cLoRa).Render("by radio")
		}
	}
	prefix := ts + " " + who + "  "
	body := lipgloss.NewStyle().Width(max(10, w-lipgloss.Width(prefix))).Render(l.Body + tail)
	return lipgloss.JoinHorizontal(lipgloss.Top, prefix, body)
}

// ---------------------------------------------------------------- chrome

func dot(c lipgloss.Color) string {
	return lipgloss.NewStyle().Foreground(c).Background(cBar).Render("●")
}

func (m *model) topBar() string {
	st := m.st
	left := sBar.Bold(true).Render(" GhostChat ") + sBar.Render(" #"+st.Room+"  ·  you: "+st.Nick+" ")

	internet, ic := "connecting…", cWarn
	switch {
	case st.LANOnly:
		internet, ic = "off", cDim
	case st.Online:
		internet, ic = "online", cOK
	case time.Since(m.started) > 45*time.Second:
		internet, ic = "offline", cBad
	}
	local, lc := "on", cOK
	switch {
	case st.LAN == "off":
		local, lc = "off", cDim
	case st.LAN != "on":
		local, lc = "problem", cBad
	}
	radio, rc := "off", cDim
	switch {
	case strings.HasPrefix(st.LoRa, "error"):
		radio, rc = "problem", cBad
	case st.LoRa != "":
		radio, rc = "on", cOK
	}
	right := sBar.Render(" Internet ") + dot(ic) + sBar.Render(" "+internet+"   Wi-Fi ") + dot(lc) +
		sBar.Render(" "+local+"   Radio ") + dot(rc) + sBar.Render(" "+radio+" ")
	if st.Queued > 0 {
		right = lipgloss.NewStyle().Foreground(cWarn).Background(cBar).Bold(true).
			Render(fmt.Sprintf(" %d waiting to send ", st.Queued)) + right
	}

	gap := m.w - lipgloss.Width(left) - lipgloss.Width(right)
	if gap < 1 {
		// Narrow terminal: keep the room name, drop details from the right.
		line := ansi.Truncate(left+right, m.w, "")
		return line + sBar.Render(strings.Repeat(" ", max(0, m.w-lipgloss.Width(line))))
	}
	return left + sBar.Render(strings.Repeat(" ", gap)) + right
}

func (m *model) sidebarView() string {
	online := 0
	for _, p := range m.peers {
		if p.Online {
			online++
		}
	}
	var b strings.Builder
	b.WriteString(sTitle.Render(fmt.Sprintf("People here (%d)", online+1)) + "\n")
	b.WriteString(lipgloss.NewStyle().Foreground(cOK).Render("●") + " " + trim(m.st.Nick, 14) + sDim.Render(" (you)") + "\n")
	for _, p := range m.peers {
		name := trim(p.Nick, 12)
		if p.Online {
			c := transportColor(p.Transport)
			b.WriteString(fmt.Sprintf("%s %-12s %s\n", lipgloss.NewStyle().Foreground(cOK).Render("●"), name,
				lipgloss.NewStyle().Foreground(c).Render(p.Transport.Label())))
		} else {
			b.WriteString(sDim.Render(fmt.Sprintf("○ %-12s away", name)) + "\n")
		}
	}
	if len(m.peers) == 0 {
		b.WriteString("\n" + sDim.Render("Nobody else yet.\nShare /invite and\nthe passphrase."))
	} else {
		b.WriteString("\n" + sDim.Render("same network = Wi-Fi\ndirect = internet\nvia relay = through\n  a helper server\nradio = LoRa"))
	}
	return sSidebar.Height(m.vp.Height).Width(sidebarWidth).Render(b.String())
}

func (m *model) View() string {
	if m.w == 0 {
		return "starting…"
	}
	body := m.vp.View()
	if m.showSidebar() {
		body = lipgloss.JoinHorizontal(lipgloss.Top, body, " ", m.sidebarView())
	}
	rule := sDim.Render(strings.Repeat("─", m.w))
	hint := "Enter send · ↑↓ scroll · Tab people · /help · Ctrl+C twice to leave"
	hs := sDim
	if time.Since(m.quitArmed) < quitWindow {
		hint, hs = "Press Ctrl+C again to leave. The chat will be erased from this computer.", lipgloss.NewStyle().Foreground(cWarn).Bold(true)
	}
	return lipgloss.JoinVertical(lipgloss.Left, m.topBar(), body, rule, m.in.View(), hs.Render(ansi.Truncate(hint, m.w, "…")))
}
