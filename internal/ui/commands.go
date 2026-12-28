// Package ui holds GhostChat's two front ends: a full-screen TUI and a
// line-oriented plain mode (for pipes, scripts, and basic terminals).
package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/atotto/clipboard"

	"ghostchat/internal/node"
)

// Options tune the front ends.
type Options struct {
	// Creator is true for the person who started the room: the waiting
	// screen then explains what to share.
	Creator bool
}

const helpText = `Commands (type them in the message box):
  /invite       show the invite again and copy it
  /people       who is here and how you are connected
  /status       check internet, local network and radio
  /name NEW     change your name
  /clear        erase the chat from your screen
  /quit         leave (the chat is erased from this computer)
Keys: Enter sends · ↑ ↓ PgUp PgDn scroll · Tab shows or hides people · Ctrl+C twice leaves`

// runCommand executes a slash command. It returns lines to show locally and
// whether to quit.
func runCommand(n *node.Node, input string) (out []string, quit bool) {
	cmd, arg, _ := strings.Cut(strings.TrimSpace(input), " ")
	arg = strings.TrimSpace(arg)
	switch strings.ToLower(cmd) {
	case "/help", "/?", "/h":
		return strings.Split(helpText, "\n"), false
	case "/quit", "/exit", "/q", "/leave":
		return nil, true
	case "/name", "/nick":
		if arg == "" {
			return []string{"Type /name followed by your new name, for example: /name Sam"}, false
		}
		if err := n.SetNick(arg); err != nil {
			return []string{"Names can be up to 32 letters."}, false
		}
		return []string{"You are now called " + arg + "."}, false
	case "/clear":
		n.ClearHistory()
		return []string{"Chat erased from this computer."}, false
	case "/invite":
		inv := n.Invite()
		copied := ""
		if clipboard.WriteAll(inv) == nil {
			copied = " (copied, just paste it)"
		}
		return []string{
			"Invite: " + inv + copied,
			"Send it with the passphrase, ideally in a different app.",
		}, false
	case "/id":
		out = []string{"Your ID: " + n.ID().String()}
		for _, a := range n.Addrs() {
			out = append(out, "  "+a.String())
		}
		return out, false
	case "/people", "/peers", "/who":
		ps := n.Peers()
		if len(ps) == 0 {
			return []string{"Nobody else is here yet."}, false
		}
		for _, p := range ps {
			out = append(out, "  "+peerLine(p))
		}
		return out, false
	case "/status":
		return statusLines(n.Status()), false
	}
	return []string{fmt.Sprintf("Unknown command %s. Type /help to see what you can do.", cmd)}, false
}

func peerLine(p node.PeerInfo) string {
	if p.Online {
		return fmt.Sprintf("● %s: here (%s)", p.Nick, p.Transport.Label())
	}
	return fmt.Sprintf("○ %s: away, last seen %s", p.Nick, ago(p.LastSeen))
}

func statusLines(st node.Status) []string {
	internet := "offline, trying to connect…"
	switch {
	case st.LANOnly:
		internet = "off (local-network-only mode)"
	case st.Online:
		internet = "online"
		if st.RelayAddrs > 0 {
			internet += " (reachable through relays too)"
		}
	}
	local := map[string]string{"on": "on, looking for people nearby", "off": "off"}[st.LAN]
	if local == "" {
		local = "not working: " + strings.TrimPrefix(st.LAN, "error: ")
	}
	radio := "off"
	if st.LoRa != "" {
		radio = "on (" + st.LoRa + ")"
		if strings.HasPrefix(st.LoRa, "error") {
			radio = "not working: " + strings.TrimPrefix(st.LoRa, "error: ")
		}
	}
	here := st.Counts[node.TDirect] + st.Counts[node.TRelay] + st.Counts[node.TLAN] + st.Counts[node.TLoRa]
	return []string{
		"Internet:       " + internet,
		"Local network:  " + local,
		"Radio:          " + radio,
		fmt.Sprintf("People here:    %d", here),
		fmt.Sprintf("Waiting to send: %d message(s)", st.Queued),
	}
}

func ago(t time.Time) string {
	if t.IsZero() {
		return "a while ago"
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	default:
		return fmt.Sprintf("%d h ago", int(d.Hours()))
	}
}

// delivery describes what happened to one of your own messages.
func delivery(l node.Line) string {
	switch {
	case l.Acks > 1:
		return fmt.Sprintf("✓ delivered to %d", l.Acks)
	case l.Acks == 1:
		return "✓ delivered"
	case l.OnLoRa:
		return "✓ sent by radio"
	}
	return "waiting to send"
}
