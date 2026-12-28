package ui

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"ghostchat/internal/node"
)

// RunPlain is a line-oriented interface: each stdin line is a message or a
// /command, and new chat lines are printed as they arrive. It returns when
// stdin closes or the user types /quit.
func RunPlain(ctx context.Context, n *node.Node, in io.Reader, out io.Writer) error {
	fmt.Fprintln(out, "Type a message and press Enter. /help shows commands, /quit leaves.")
	lines := make(chan string)
	go func() {
		sc := bufio.NewScanner(in)
		sc.Buffer(make([]byte, 64*1024), 64*1024)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()

	var lastSeq uint64
	delivered := map[uint64]bool{}
	flush := func() {
		hist := n.History()
		sort.Slice(hist, func(i, j int) bool { return hist[i].Seq < hist[j].Seq })
		for _, l := range hist {
			if l.Seq > lastSeq {
				lastSeq = l.Seq
				fmt.Fprintln(out, plainLine(l))
			} else if l.Mine && l.Acks > 0 && !delivered[l.Seq] {
				fmt.Fprintf(out, "  ✓ delivered: %q\n", trim(l.Body, 40))
			}
			if l.Mine && l.Acks > 0 {
				delivered[l.Seq] = true
			}
		}
	}
	flush()
	t := time.NewTicker(500 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done(): // Ctrl+C / SIGTERM
			flush()
			return nil
		case <-n.Changed():
			flush()
		case <-t.C:
			flush()
		case text, ok := <-lines:
			if !ok {
				flush()
				return nil
			}
			text = strings.TrimSpace(text)
			if text == "" {
				continue
			}
			if strings.HasPrefix(text, "/") {
				res, quit := runCommand(n, text)
				for _, l := range res {
					fmt.Fprintln(out, "  "+l)
				}
				if quit {
					return nil
				}
				continue
			}
			if _, err := n.Send(text); err != nil {
				fmt.Fprintln(out, "  Not sent: "+err.Error())
			}
			flush()
		}
	}
}

func plainLine(l node.Line) string {
	ts := l.TS.Format("15:04:05")
	switch {
	case l.System:
		return fmt.Sprintf("[%s] · %s", ts, l.Body)
	case l.Mine:
		return fmt.Sprintf("[%s] you: %s", ts, l.Body)
	}
	via := ""
	if l.Via == node.TLoRa {
		via = " (by radio)"
	}
	return fmt.Sprintf("[%s] %s: %s%s", ts, l.Nick, l.Body, via)
}

func trim(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
