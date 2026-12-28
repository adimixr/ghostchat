# GhostChat

**Private chat with no servers.** There's no account and no sign-up. Your computer talks directly to your friends' computers, messages are encrypted, and nothing is saved: when you close GhostChat, the chat is gone.

It works over the internet, and also **without internet** between people on the same Wi-Fi or phone hotspot.

**[⬇ Download GhostChat](https://github.com/adimixr/ghostchat/releases/latest)** for Windows, Mac or Linux. Nothing to install: unzip it and open it.

---

## Quick start

### 1. Open it

| Computer | What to do |
|---|---|
| **Windows** | Double-click `ghostchat.exe`. If you see *"Windows protected your PC"*, click **More info → Run anyway**. If the firewall asks, click **Allow**. |
| **Mac** | Double-click **Start GhostChat.command**. If the Mac blocks it: **System Settings → Privacy & Security → Open Anyway**. |
| **Linux** | Double-click `start-ghostchat.sh`, or run `./ghostchat` in a terminal. |

You'll see:

```
╭──────────────────────────────────────────╮
│  GhostChat                               │
│  Private chat with no servers.           │
│  Messages are encrypted and never saved. │
╰──────────────────────────────────────────╯

What would you like to do?

  1  Start a new room
  2  Join a room someone invited you to
  3  How does this work?
```

### 2a. Start a room (you're inviting people)

Type **1**. GhostChat asks for a room name, your name and a passphrase. Just press Enter to accept the suggestions. Then it shows what to send your friends:

```
✓ Your room "amber-fox" is ready.

Send your friends these two things, ideally in different apps:

    Invite       amber-fox@12D3KooW…/a3f   ← copied, just paste it
    Passphrase   maple-river-cloud-tiger-42
```

For example, send the invite by text message and tell them the passphrase on a call.

### 2b. Join a room (someone invited you)

Type **2**, paste the invite, then type the passphrase. You won't see it as you type; that's normal. If the passphrase is wrong, GhostChat tells you right away.

### 3. Chat

```
 GhostChat  #amber-fox · you: Aditya          Internet ● online   Wi-Fi ● on   Radio ● off
 18:16 · Priya joined (same network).                       │ People here (2)
 18:16 you    hi!  ✓ delivered                              │ ● Aditya (you)
 18:16 Priya  hello back                                    │ ● Priya   same network
 ──────────────────────────────────────────────────────────────────────────────────────
 › Type a message and press Enter  (/help for more)
 Enter send · ↑↓ scroll · Tab people · /help · Ctrl+C twice to leave
```

| You see | It means |
|---|---|
| `waiting to send` | Nobody has received it yet. It goes out by itself as soon as someone connects. |
| `✓ delivered` | Someone received it. |
| `same network` | That person is on your Wi-Fi (fastest). |
| `direct` | Connected over the internet. |
| `via relay` | Connected through a helper server. Still fully encrypted. |

**To leave:** press **Ctrl+C twice**, or type `/quit`. The chat is erased from your computer.

Other commands: `/invite` (show and copy the invite again), `/name Sam` (change your name), `/people`, `/status`, `/clear`, `/help`.

### Nothing happening?

- The **first connection over the internet can take up to 2 minutes**. On the same Wi-Fi it takes a few seconds.
- The other person must have GhostChat open, in the same room.
- **Windows:** if the firewall asked, you need to click **Allow**.
- **No internet at all?** People on the same Wi-Fi or phone hotspot can still chat.
- **Trying it alone?** Open GhostChat twice on one computer: start a room in one window and join it from the other.

---

## Sharing GhostChat with friends

The easiest way: send friends the link to the **[latest release](https://github.com/adimixr/ghostchat/releases/latest)** and they pick the zip for their computer.

To build the same zips yourself:

```bash
go run ./tools/package
```

This creates `dist/` with one zip per platform. Each zip contains the program, a double-click launcher (Mac/Linux), and a plain-text **How to use.txt** ([docs/HOW-TO-USE.txt](docs/HOW-TO-USE.txt)).

| Send this zip | To someone with |
|---|---|
| `GhostChat-Windows.zip` | Windows 10/11 |
| `GhostChat-Mac-Apple-Silicon.zip` | a Mac from 2020 or later (M1/M2/M3/M4) |
| `GhostChat-Mac-Intel.zip` | an older Mac |
| `GhostChat-Linux.zip` / `GhostChat-Linux-ARM.zip` | a Linux PC / a Raspberry Pi |

## Building it yourself

You need [Go](https://go.dev/dl/) 1.26 or newer.

```bash
go build -o ghostchat .     # ghostchat.exe on Windows
go test ./...
```

## Shortcuts for terminal users

The guided setup asks for anything you leave out, so these are all optional:

```bash
ghostchat start family --name Aditya           # start a room called "family"
ghostchat join family@12D3KooW…/a3f            # join (or just: ghostchat family@12D3KooW…/a3f)
ghostchat start field-team --lan-only          # no internet: same Wi-Fi/hotspot only
ghostchat join family@… --plain                # simple line-by-line mode, good for scripts
```

| Option | What it does |
|---|---|
| `--name NAME` | your name in the chat |
| `--lan-only` | never use the internet; only people on the same network |
| `--plain` | line-by-line mode instead of the full screen |
| `--secret …` / `GHOSTCHAT_SECRET` | give the passphrase up front. Typing it when asked is safer, because flags end up in shell history. |
| `--ephemeral` | use a temporary ID for this session |
| `--lora COM5` | also chat over a Meshtastic LoRa radio (see below) |
| `--relay ADDR` | use your own relay server (see below) |
| `--no-upnp`, `--no-lan`, `--log FILE` | don't open router ports / don't search the local network / write technical logs |

---

## How it works (technical)

| Path | Range | Mechanism |
|---|---|---|
| **direct** | global | libp2p over QUIC/TCP, IPv4 and IPv6. UPnP/NAT-PMP port mapping, then DCUtR hole punching. |
| **via relay** | global | Circuit-relay v2 through public relays, or your own (`ghostchat relay`). The session moves to a direct connection when hole punching succeeds. |
| **same network** | LAN / hotspot | Encrypted UDP broadcast and multicast beacons on port 47474, then a direct libp2p connection. |
| **radio** | 10+ km line of sight | Encrypted frames on a Meshtastic radio's `PRIVATE_APP` port, sent over USB serial. |

**Discovery.** Members announce themselves on the public IPFS DHT under a *rendezvous key*, a one-way hash of the room key. Someone who doesn't know the passphrase can't tell which room a record belongs to. The `@peerID` part of an invite is a shortcut for the first dial.

**Delivery and the offline queue.** A message goes to every member you have a session with, and members forward it to theirs, so a room works even when not everyone can reach everyone. Copies are dropped by message ID. Each new session starts by swapping the IDs of recent messages and sending whatever the other side is missing. When the internet drops, your messages are held in memory as *waiting to send*. LAN and radio keep working, and the queue is delivered by the next session on any path. Messages from the last 24 hours (up to 256) are synced, so someone who joins late sees recent context.

### Security model

| Layer | What it does |
|---|---|
| Room key | Argon2id (64 MiB, 3 passes) over the passphrase, salted with the room name, then HKDF into separate keys for messages and beacons, plus a room ID for signatures and the rendezvous key. |
| Frame encryption | ChaCha20-Poly1305 with a random 96-bit nonce on every hello, message, ack and beacon. Without the passphrase, all you see is random bytes. |
| Membership proof | The first frame of each session is a sealed *hello* bound to both peers' libp2p identities, so it can't be replayed. The side that receives the connection says nothing until the dialer proves it knows the key. |
| Author signatures | Each message is signed with the author's Ed25519 identity key and bound to the room. Members can relay messages but can't alter or forge them. If two people share a name, the chat shows a key fingerprint after each (`Sam·x7Yz9q`). |
| Transport | libp2p Noise/TLS 1.3, mutually authenticated by peer ID. Relays only ever see doubly encrypted bytes. |
| Memory only | History lives in RAM and is dropped on exit. The only file written is the 32-byte identity key (`--ephemeral` avoids even that). |
| Invite check | The `/a3f` at the end of an invite is 12 bits derived from the room key, so a mistyped passphrase is caught at once. One in 4,096 wrong passphrases also matches, so the check can't confirm a guess by itself, and each guess still costs a full Argon2id run. |

**Passphrases.** Suggested passphrases are four random words from a 532-word list plus a number, about 42.7 bits. With Argon2id that means decades of GPU time per room. Anyone who sees the invite, captures traffic, or finds the rendezvous key can try guesses offline, so weak passphrases are the real risk. GhostChat warns about passphrases shorter than 12 characters.

**What others can still see.** Your IP address is visible to peers you connect to, to DHT nodes and to relays. DHT nodes can see which peer IDs share a rendezvous key ("these peers are in the same room", but not which room). Someone on the LAN can see beacons on UDP 47474. Tor/Nym routing is **not** implemented.

### LoRa (Meshtastic)

```bash
ghostchat start field-team --lan-only --lora COM5               # Windows
ghostchat join field-team@… --lora /dev/ttyUSB0 --lora-channel 1  # Linux
```

- Any Meshtastic node connected by USB works, and the rest of the mesh relays the frames without being able to read them.
- A member with both internet and a radio **bridges** the two: messages from the internet go out over LoRa, and LoRa messages go out to internet members.
- **Size limit:** name plus message must fit in about **89 characters**. Longer messages go over the internet/Wi-Fi only, with a notice. Radio messages show `✓ sent by radio`, because LoRa has no delivery confirmations.
- **Untested on real hardware.** The serial framing and protobuf fields were checked against `meshtastic/protobufs` and the official Python client, and are covered by golden-byte tests and a simulated radio mesh.

### Your own relay (optional)

Public relays cut relayed connections after 2 minutes or 128 KiB. GhostChat reconnects and resyncs automatically, but if members sit behind CGNAT or a phone hotspot where hole punching fails, a small VPS gives smoother chat:

```bash
ghostchat relay --port 4001             # on the server; prints the --relay address
ghostchat join family@… --relay /ip4/203.0.113.7/udp/4001/quic-v1/p2p/12D3KooW...
```

### Notes and limits

- A second GhostChat window on the same computer automatically uses a temporary ID, so the two windows can talk to each other.
- Clearing memory is best effort: Go can't guarantee every copy of a string is overwritten. Nothing reaches disk unless the OS swaps memory out.
- Hole punching between two different real-world networks (e.g. home Wi-Fi ↔ phone hotspot) hasn't been verified yet. Relays are the fallback.

### Differences from the original blueprint

| Blueprint | Here | Why |
|---|---|---|
| Iroh (Rust) | go-libp2p (Go) | No Rust toolchain on the build machine, and the blueprint lists Go + libp2p as an option. libp2p provides the same pieces: key-based IDs, QUIC, hole punching, relays. |
| Mainline DHT | libp2p Kademlia (IPFS Amino DHT) | libp2p's native DHT, which works with its relays and hole punching. |
| Plain mDNS | Encrypted UDP beacons | mDNS would broadcast your ID to everyone on the network. Beacons are readable only by room members. |
| iroh-gossip | Flooding over authenticated streams, plus ID-based sync | Delivery confirmations and the offline queue need per-peer sessions anyway. |
| Tor / Nym | Not implemented | Out of scope for this version. |

### Code layout

```
main.go, wizard.go        commands and the guided setup
internal/roomkey          Argon2id + HKDF key schedule, ChaCha20-Poly1305 frames, invite check
internal/wire             signed message, hello and ack encodings
internal/identity         Ed25519 identity ↔ libp2p peer ID
internal/node             host, DHT rendezvous, relays, sessions, sync, LAN beacons, invites
internal/lora             Meshtastic serial protocol (hand-encoded protobuf)
internal/ui               full-screen chat and plain line mode
internal/words            word list for passphrases and room names
tools/package             builds the shareable zips in dist/
docs/HOW-TO-USE.txt       the one-page guide shipped in every zip
```
