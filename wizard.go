package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/charmbracelet/lipgloss"
	"golang.org/x/term"

	"ghostchat/internal/node"
	"ghostchat/internal/roomkey"
	"ghostchat/internal/words"
)

// The guided setup: plain questions, sensible defaults, and a check that
// catches a mistyped passphrase before anyone sits waiting for nothing.

var (
	styleTitle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#9D7CFF"))
	styleOK    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#4CC38A"))
	styleBad   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#E5676B"))
	styleWarn  = lipgloss.NewStyle().Foreground(lipgloss.Color("#E5B454"))
	styleDim   = lipgloss.NewStyle().Foreground(lipgloss.Color("#8A8A9E"))
	styleKey   = lipgloss.NewStyle().Bold(true)
	styleBox   = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("#9D7CFF")).Padding(0, 2)
)

var (
	stdin      = bufio.NewReader(os.Stdin)
	errNoInput = errors.New("no more input")
)

func readLine() (string, error) {
	s, err := stdin.ReadString('\n')
	if err != nil && s == "" {
		return "", errNoInput
	}
	return strings.TrimSpace(s), nil
}

// ask shows a question and returns the answer, or def if the answer is empty.
func ask(question, def string) (string, error) {
	fmt.Print(question)
	if def != "" {
		fmt.Print(styleDim.Render(" (Enter = " + def + ")"))
	}
	fmt.Print(": ")
	s, err := readLine()
	if err != nil {
		return "", err
	}
	if s == "" {
		return def, nil
	}
	return s, nil
}

// askHidden reads without showing what is typed (pasting works too).
// It is a variable so tests can script the answers.
var askHidden = func(question string) (string, error) {
	fmt.Print(question + " ")
	b, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Println()
	if err != nil {
		return "", errNoInput
	}
	return strings.TrimSpace(string(b)), nil
}

func pause(msg string) {
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return
	}
	fmt.Print(styleDim.Render(msg) + " ")
	_, _ = readLine()
}

func runWizard() error {
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		printUsage(nil)
		return nil
	}
	fmt.Println()
	fmt.Println(styleBox.Render(styleTitle.Render("GhostChat") + "\n" +
		"Private chat with no servers.\nMessages are encrypted and never saved."))
	for {
		fmt.Println()
		fmt.Println("What would you like to do?")
		fmt.Println()
		fmt.Println("  " + styleKey.Render("1") + "  Start a new room")
		fmt.Println("  " + styleKey.Render("2") + "  Join a room someone invited you to")
		fmt.Println("  " + styleKey.Render("3") + "  How does this work?")
		fmt.Println()
		choice, err := ask("Type 1, 2 or 3 and press Enter", "")
		if err != nil {
			return nil
		}
		switch strings.TrimSpace(strings.ToLower(choice)) {
		case "1", "start":
			fmt.Println()
			return chat(chatOpts{beaconPort: node.DefaultBeaconPort}, true)
		case "2", "join":
			fmt.Println()
			return chat(chatOpts{beaconPort: node.DefaultBeaconPort}, false)
		case "3", "help", "?":
			explain()
		case "q", "quit", "exit":
			return nil
		default:
			if inv, err := node.ParseInvite(choice); err == nil && inv.Peer != "" {
				fmt.Println() // they pasted an invite straight away
				return chat(chatOpts{beaconPort: node.DefaultBeaconPort, invite: inv}, false)
			}
			fmt.Println(styleWarn.Render("Please type 1, 2 or 3."))
		}
	}
}

func explain() {
	fmt.Println()
	fmt.Println(styleTitle.Render("How GhostChat works"))
	fmt.Println(`
  • There is no server and no account. Your computer talks straight to your
    friends' computers, over the internet or over the same Wi-Fi.
  • One person starts a room and gets an invite: a line of text such as
    ` + styleKey.Render("amber-fox@12D3KooW…/a3f") + `. They send it to their friends together
    with the room's passphrase, ideally in a different app.
  • Friends choose "Join a room" and paste both in. Only people who know the
    passphrase can read anything, not even the internet providers in between.
  • Nothing is saved. When you leave, the chat is erased from this computer.
  • No internet? People on the same Wi-Fi or phone hotspot can still chat.`)
}

func defaultNick() string {
	if u, err := user.Current(); err == nil {
		name := filepath.Base(strings.ReplaceAll(u.Username, `\`, "/"))
		if name != "" && len(name) <= 32 && name != "." && name != "root" {
			return name
		}
	}
	return "guest"
}

// fillIn asks for anything not given on the command line, in the order a
// person would expect, and derives the room key.
func fillIn(o *chatOpts, start bool) error {
	need := func(what, how string) error {
		return fmt.Errorf("%s is missing. %s", what, how)
	}

	// 1. Which room.
	if start {
		for {
			if o.room == "" {
				if !o.interactive {
					return need("The room name", "Use: ghostchat start ROOM")
				}
				fmt.Println(styleDim.Render("Pick a short name for your room. Only letters, numbers and dashes."))
				r, err := ask("Room name", words.RoomName())
				if err != nil {
					return err
				}
				o.room = r
			}
			room, err := roomkey.NormalizeRoom(strings.ReplaceAll(strings.TrimSpace(o.room), " ", "-"))
			if err == nil {
				o.room = room
				break
			}
			if !o.interactive {
				return err
			}
			fmt.Println(styleWarn.Render("That name won't work. Use letters, numbers and dashes, like family-chat."))
			o.room = ""
		}
	} else {
		for o.invite.Room == "" {
			if !o.interactive {
				return need("The invite", "Use: ghostchat join INVITE")
			}
			fmt.Println(styleDim.Render("Paste the invite you were sent. It looks like family@12D3KooW…/a3f"))
			fmt.Println(styleDim.Render("(To paste: right-click, or Ctrl+V / Cmd+V.)"))
			s, err := ask("Invite", "")
			if err != nil {
				return err
			}
			inv, perr := node.ParseInvite(s)
			if perr != nil {
				fmt.Println(styleWarn.Render("Hmm, " + perr.Error() + "."))
				continue
			}
			o.invite = inv
		}
		o.room = o.invite.Room
	}

	// 2. Passphrase: for joiners right away, so a typo is caught at once.
	if !start {
		if err := passphrase(o, false); err != nil {
			return err
		}
	}

	// 3. Name.
	if o.nick == "" {
		def := defaultNick()
		if o.interactive {
			fmt.Println()
			n, err := ask("Your name in the chat", def)
			if err != nil {
				return err
			}
			def = n
		}
		o.nick = def
	}
	if utf8.RuneCountInString(o.nick) == 0 || len(o.nick) > 32 {
		return errors.New("your name can be up to 32 letters")
	}

	if start {
		return passphrase(o, true)
	}
	return nil
}

func passphrase(o *chatOpts, start bool) error {
	if o.secret == "" {
		o.secret = os.Getenv("GHOSTCHAT_SECRET")
	}
	for {
		if o.secret == "" {
			if !o.interactive {
				return errors.New("no passphrase. Run GhostChat in a terminal to type it, or set GHOSTCHAT_SECRET")
			}
			var err error
			if start {
				err = askNewPassphrase(o)
			} else {
				fmt.Println()
				o.secret, err = askHidden("Passphrase " + styleDim.Render("(you won't see it as you type; pasting works too):"))
			}
			if err != nil {
				return err
			}
			if o.secret == "" {
				continue
			}
		}
		keys, err := roomkey.Derive(o.room, o.secret)
		if err != nil {
			return err
		}
		if !start && o.invite.Check != "" && keys.Check != o.invite.Check {
			if !o.interactive {
				return errors.New("that passphrase doesn't match the invite. Check the spelling, spaces and capital letters")
			}
			fmt.Println(styleBad.Render("✗ That passphrase doesn't match the invite.") +
				" Check the spelling, spaces and capital letters, then try again.")
			o.secret = ""
			continue
		}
		if !start && o.invite.Check != "" && o.interactive {
			fmt.Println(styleOK.Render("✓ Passphrase matches the invite."))
		}
		o.keys = keys
		if !o.suggestedSecret && utf8.RuneCountInString(o.secret) < 12 {
			fmt.Println(styleWarn.Render("Note: this passphrase is short, so it is easier to guess. Four random words is much safer."))
		}
		return nil
	}
}

func askNewPassphrase(o *chatOpts) error {
	suggestion := words.Passphrase()
	fmt.Println()
	fmt.Println("Everyone who joins needs the room's " + styleKey.Render("passphrase") + ". Here's a strong one:")
	fmt.Println()
	fmt.Println("    " + styleOK.Render(suggestion))
	fmt.Println()
	choice, err := ask("Press Enter to use it, or type 2 to make up your own", "")
	if err != nil {
		return err
	}
	if strings.TrimSpace(choice) == "" {
		o.secret, o.suggestedSecret = suggestion, true
		return nil
	}
	for {
		a, err := askHidden("Your passphrase " + styleDim.Render("(you won't see it as you type):"))
		if err != nil {
			return err
		}
		if a == "" {
			continue
		}
		b, err := askHidden("Type it once more to make sure:")
		if err != nil {
			return err
		}
		if a == b {
			o.secret = a
			return nil
		}
		fmt.Println(styleWarn.Render("Those didn't match. Let's try again."))
	}
}

// shareCard tells the room's creator exactly what to send.
func shareCard(o chatOpts, invite string, copied bool) {
	pass := styleOK.Render(o.secret)
	if !o.suggestedSecret {
		pass = styleDim.Render("(the one you typed)")
	}
	note := ""
	if copied {
		note = styleDim.Render("  ← copied, just paste it")
	}
	fmt.Println()
	fmt.Println(styleOK.Render("✓ Your room “" + o.keys.Room + "” is ready."))
	fmt.Println()
	fmt.Println("Send your friends these two things, ideally in different apps:")
	fmt.Println()
	fmt.Println("    Invite       " + styleKey.Render(invite) + note)
	fmt.Println("    Passphrase   " + pass)
	fmt.Println()
	fmt.Println("They open GhostChat, choose " + styleKey.Render("2  Join a room") + ", and paste them in.")
	fmt.Println(styleDim.Render("Don't have GhostChat? Send them the GhostChat file for their computer too."))
	fmt.Println()
	pause("Press Enter to open the chat…")
}
