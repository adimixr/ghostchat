// GhostChat: a private, serverless, terminal messenger that works across the
// internet (P2P with hole punching and relay fallback), on a LAN or hotspot
// with no internet at all, and optionally over LoRa radio.
//
// Run it with no arguments (or double-click it) for a guided setup.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/atotto/clipboard"
	golog "github.com/ipfs/go-log/v2"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/gologshim"
	manet "github.com/multiformats/go-multiaddr/net"
	"golang.org/x/term"

	"ghostchat/internal/identity"
	"ghostchat/internal/lora"
	"ghostchat/internal/node"
	"ghostchat/internal/roomkey"
	"ghostchat/internal/ui"
)

const version = "0.2.0"

const usage = `GhostChat %s: private chat with no servers. Messages are encrypted and never saved.

Easiest: run "ghostchat" with nothing after it (or double-click it) and answer
the questions.

Shortcuts:
  ghostchat start [ROOM]       start a room; you get an invite to send to friends
  ghostchat join  [INVITE]     join using an invite someone sent you
  ghostchat INVITE             same as join
  ghostchat relay              run a helper relay on a server (optional, advanced)
  ghostchat id                 show your GhostChat ID

Anything you leave out is asked for. Options for start and join:
`

// instanceLockAddr is held by the running GhostChat that owns the saved
// identity, so a second window on the same computer uses a temporary one
// (two windows with one identity could never see each other).
const instanceLockAddr = "127.0.0.1:47475"

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

type chatOpts struct {
	room, secret, nick                string
	invite                            node.Invite
	keys                              *roomkey.Keys
	lanOnly, noLAN, forceRelay, plain bool
	noUPnP, ephemeral                 bool
	relays                            multiFlag
	loraPort                          string
	loraChannel                       uint
	port, beaconPort                  int
	logFile, identityPath             string

	// set by the guided flow
	interactive     bool
	suggestedSecret bool
}

func main() {
	enableANSI()
	args := os.Args[1:]
	guided := len(args) == 0
	var err error
	switch {
	case guided:
		err = runWizard()
	case args[0] == "start":
		err = runChat(args[1:], true)
	case args[0] == "join":
		err = runChat(args[1:], false)
	case args[0] == "relay":
		err = runRelay(args[1:])
	case args[0] == "id":
		err = runID(args[1:])
	case args[0] == "version" || args[0] == "--version" || args[0] == "-v":
		fmt.Println("ghostchat", version)
	case args[0] == "help" || args[0] == "--help" || args[0] == "-h":
		printUsage(nil)
	case strings.Contains(args[0], "@"):
		err = runChat(args, false) // "ghostchat family@12D3…" means join
	default:
		fmt.Fprintf(os.Stderr, "I don't know the command %q.\n\n", args[0])
		printUsage(nil)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr)
		fmt.Fprintln(os.Stderr, styleBad.Render("✗ "+friendlyError(err)))
	}
	if guided {
		pause("\nPress Enter to close this window.")
	}
	if err != nil {
		os.Exit(1)
	}
}

func friendlyError(err error) string {
	s := err.Error()
	switch {
	case strings.Contains(s, "listen udp") && strings.Contains(s, "bind"):
		return "Another program is using GhostChat's network port. Close other GhostChat windows and try again. (" + s + ")"
	case strings.Contains(s, "open COM") || strings.Contains(s, "open /dev/"):
		return "Couldn't open the radio. Check that it is plugged in and that the port name is right. (" + s + ")"
	}
	if r, size := utf8.DecodeRuneInString(s); size > 0 {
		s = string(unicode.ToUpper(r)) + s[size:]
	}
	return s
}

func chatFlags(o *chatOpts) *flag.FlagSet {
	fs := flag.NewFlagSet("ghostchat", flag.ContinueOnError)
	fs.StringVar(&o.room, "room", "", "room name (for start)")
	fs.StringVar(&o.secret, "secret", "", "room passphrase (safer: leave it out and type it when asked)")
	fs.StringVar(&o.nick, "nick", "", "your name in the chat")
	fs.StringVar(&o.nick, "name", "", "same as --nick")
	fs.BoolVar(&o.lanOnly, "lan-only", false, "no internet: only people on the same Wi-Fi/hotspot (and radio)")
	fs.BoolVar(&o.noLAN, "no-lan", false, "don't look for people on the local network")
	fs.Var(&o.relays, "relay", "your own relay `address` from \"ghostchat relay\" (repeatable)")
	fs.BoolVar(&o.forceRelay, "force-relay", false, "always get relay addresses (for very strict networks)")
	fs.BoolVar(&o.noUPnP, "no-upnp", false, "don't ask the router to open ports (UPnP / NAT-PMP)")
	fs.StringVar(&o.loraPort, "lora", "", "Meshtastic radio port, e.g. COM5 or /dev/ttyUSB0")
	fs.UintVar(&o.loraChannel, "lora-channel", 0, "Meshtastic channel number")
	fs.IntVar(&o.port, "port", 0, "network port to listen on (0 = pick one)")
	fs.IntVar(&o.beaconPort, "beacon-port", node.DefaultBeaconPort, "UDP port for finding people on the local network")
	fs.BoolVar(&o.ephemeral, "ephemeral", false, "use a temporary ID for this session")
	fs.StringVar(&o.identityPath, "identity", "", "file that stores your ID (default: your settings folder)")
	fs.BoolVar(&o.plain, "plain", false, "simple line-by-line mode instead of the full-screen chat")
	fs.StringVar(&o.logFile, "log", "", "write technical logs to this file (for troubleshooting)")
	return fs
}

func printUsage(fs *flag.FlagSet) {
	fmt.Fprintf(os.Stderr, usage, version)
	if fs == nil {
		fs = chatFlags(&chatOpts{})
	}
	fs.SetOutput(os.Stderr)
	fs.PrintDefaults()
}

// parseInterleaved lets flags appear before or after positional arguments.
func parseInterleaved(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return pos, nil
		}
		pos = append(pos, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

func setupLogging(file string) {
	// quic-go and libp2p must never print over the chat screen.
	os.Setenv("QUIC_GO_DISABLE_RECEIVE_BUFFER_WARNING", "true")
	cfg := golog.Config{Format: golog.PlaintextOutput, Level: golog.LevelFatal}
	if file != "" {
		cfg.File, cfg.Level = file, golog.LevelInfo
		if f, err := os.OpenFile(file, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
			log.SetOutput(f)
		}
	} else {
		log.SetOutput(io.Discard)
	}
	golog.SetupLogging(cfg)
	gologshim.SetDefaultHandler(golog.SlogHandler())
}

func loadIdentity(path string, ephemeral bool) (*identity.Identity, error) {
	if ephemeral {
		return identity.Ephemeral()
	}
	if path == "" {
		var err error
		if path, err = identity.DefaultPath(); err != nil {
			return nil, err
		}
	}
	id, _, err := identity.LoadOrCreate(path)
	return id, err
}

func runChat(args []string, start bool) error {
	var o chatOpts
	fs := chatFlags(&o)
	fs.Usage = func() { printUsage(fs) }
	pos, err := parseInterleaved(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if len(pos) > 0 {
		if start {
			if o.room == "" {
				o.room = pos[0]
			}
		} else if o.invite, err = node.ParseInvite(pos[0]); err != nil {
			return err
		}
	}
	if !start && o.invite.Room == "" && o.room != "" {
		if o.invite, err = node.ParseInvite(o.room); err != nil {
			return err
		}
	}
	return chat(o, start)
}

func chat(o chatOpts, start bool) error {
	o.interactive = term.IsTerminal(int(os.Stdin.Fd()))
	plain := o.plain || !term.IsTerminal(int(os.Stdout.Fd()))
	setupLogging(o.logFile)

	// Ask for whatever is missing.
	if err := fillIn(&o, start); err != nil {
		return err
	}

	// One GhostChat per saved identity: a second window gets a temporary ID.
	usingSaved := !o.ephemeral
	var lockNote string
	if lock, err := net.Listen("tcp", instanceLockAddr); err == nil {
		defer lock.Close()
	} else if usingSaved && o.identityPath == "" {
		o.ephemeral = true
		lockNote = "Another GhostChat window is open on this computer, so this one uses a temporary ID."
	}
	id, err := loadIdentity(o.identityPath, o.ephemeral)
	if err != nil {
		return fmt.Errorf("couldn't load your ID: %w", err)
	}

	inv := node.FormatInvite(o.keys.Room, id.PeerID, o.keys.Check)
	copied := false
	if start && !plain {
		copied = clipboard.WriteAll(inv) == nil
	}
	if start && o.interactive && !plain {
		shareCard(o, inv, copied)
	}

	var relays []peer.AddrInfo
	for _, r := range o.relays {
		ai, err := peer.AddrInfoFromString(r)
		if err != nil {
			return fmt.Errorf("--relay %q isn't a valid relay address: %w", r, err)
		}
		relays = append(relays, *ai)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var radio *lora.Radio
	if o.loraPort != "" {
		radio, err = lora.Open(o.loraPort, lora.Options{Channel: uint32(o.loraChannel)})
		if err != nil {
			return err
		}
		if err := radio.Start(ctx); err != nil {
			return fmt.Errorf("radio: %w", err)
		}
	}

	if !plain {
		fmt.Println("Connecting…")
	}
	n, err := node.New(ctx, node.Config{
		Keys:       o.keys,
		Identity:   id,
		Nick:       o.nick,
		InvitePeer: o.invite.Peer,
		ListenPort: o.port,
		LANOnly:    o.lanOnly,
		NoLAN:      o.noLAN,
		BeaconPort: o.beaconPort,
		ForceRelay: o.forceRelay,
		NoUPnP:     o.noUPnP,
		Relays:     relays,
		LoRa:       radio,
	})
	if err != nil {
		return err
	}
	defer n.Close()

	n.Notice(fmt.Sprintf("You are in #%s as %s. Messages are end-to-end encrypted and are erased from this computer when you leave.", o.keys.Room, o.nick))
	if o.lanOnly {
		n.Notice("Local-network-only mode: you can chat with people on the same Wi-Fi or hotspot.")
	}
	if lockNote != "" {
		n.Notice(lockNote)
	}
	if plain && start {
		n.Notice("Invite: " + inv)
		n.Notice("Send your friends the invite and the passphrase (ideally in different apps).")
	}

	if plain {
		err = ui.RunPlain(ctx, n, os.Stdin, os.Stdout)
	} else {
		err = ui.RunTUI(ctx, n, ui.Options{Creator: start})
	}
	n.ClearHistory()
	if err == nil && !plain {
		fmt.Printf("You left #%s. The chat was erased from this computer.\n", o.keys.Room)
	}
	return err
}

func runRelay(args []string) error {
	fs := flag.NewFlagSet("relay", flag.ContinueOnError)
	port := fs.Int("port", 4001, "UDP (QUIC) and TCP port to listen on")
	idPath := fs.String("identity", "", "relay identity key (default: settings folder/ghostchat/relay.key)")
	if _, err := parseInterleaved(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	setupLogging("")
	path := *idPath
	if path == "" {
		def, err := identity.DefaultPath()
		if err != nil {
			return err
		}
		path = filepath.Join(filepath.Dir(def), "relay.key")
	}
	id, _, err := identity.LoadOrCreate(path)
	if err != nil {
		return err
	}
	h, err := node.StartRelay(id, *port)
	if err != nil {
		return err
	}
	defer h.Close()
	fmt.Println("GhostChat relay running. It forwards encrypted bytes only and keeps no logs.")
	var public []string
	for _, a := range h.Addrs() {
		if manet.IsPublicAddr(a) {
			public = append(public, fmt.Sprintf("  --relay %s/p2p/%s", a, h.ID()))
		}
	}
	if len(public) > 0 {
		fmt.Println("Members add one of these to start/join:")
		fmt.Println(strings.Join(public, "\n"))
	} else {
		fmt.Println("No public IP on this machine's interfaces. If it is reachable from the")
		fmt.Println("internet (VPS, port forward), members use your public IP with this ID:")
		fmt.Printf("  --relay /ip4/<PUBLIC-IP>/udp/%d/quic-v1/p2p/%s\n", *port, h.ID())
		fmt.Println("Local addresses:")
		for _, a := range h.Addrs() {
			fmt.Printf("  %s/p2p/%s\n", a, h.ID())
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	<-ctx.Done()
	return nil
}

func runID(args []string) error {
	fs := flag.NewFlagSet("id", flag.ContinueOnError)
	idPath := fs.String("identity", "", "identity key file")
	if _, err := parseInterleaved(fs, args); err != nil {
		return err
	}
	id, err := loadIdentity(*idPath, false)
	if err != nil {
		return err
	}
	fmt.Println(id.PeerID)
	return nil
}
