// Command package builds ready-to-share GhostChat downloads:
//
//	go run ./tools/package
//
// It writes one zip per platform into dist/. Each zip holds the program, a
// double-click launcher where the platform needs one, and "How to use.txt".
// Zip entries carry Unix permissions, so Mac and Linux users don't have to
// run chmod.
package main

import (
	"archive/zip"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

type target struct {
	name, goos, goarch string
}

var targets = []target{
	{"GhostChat-Windows", "windows", "amd64"},
	{"GhostChat-Mac-Apple-Silicon", "darwin", "arm64"},
	{"GhostChat-Mac-Intel", "darwin", "amd64"},
	{"GhostChat-Linux", "linux", "amd64"},
	{"GhostChat-Linux-ARM", "linux", "arm64"}, // e.g. Raspberry Pi
}

const macLauncher = `#!/bin/bash
# Double-click this file to start GhostChat.
cd "$(dirname "$0")"
./ghostchat
`

const linuxLauncher = `#!/bin/sh
# Start GhostChat in a terminal window.
cd "$(dirname "$0")"
if [ -t 0 ]; then exec ./ghostchat; fi
for t in x-terminal-emulator gnome-terminal konsole xfce4-terminal xterm; do
  if command -v "$t" >/dev/null 2>&1; then exec "$t" -e ./ghostchat; fi
done
echo "Open a terminal in this folder and run ./ghostchat"
`

func main() {
	guide, err := os.ReadFile(filepath.Join("docs", "HOW-TO-USE.txt"))
	check(err)
	check(os.MkdirAll("dist", 0o755))
	tmp, err := os.MkdirTemp("", "ghostchat-build-")
	check(err)
	defer os.RemoveAll(tmp)

	for _, t := range targets {
		exe := "ghostchat"
		if t.goos == "windows" {
			exe += ".exe"
		}
		bin := filepath.Join(tmp, t.name, exe)
		fmt.Printf("building %-30s", t.name)
		cmd := exec.Command("go", "build", "-trimpath", "-ldflags", "-s -w", "-o", bin, ".")
		cmd.Env = append(os.Environ(), "GOOS="+t.goos, "GOARCH="+t.goarch, "CGO_ENABLED=0")
		cmd.Stderr = os.Stderr
		check(cmd.Run())

		files := []entry{{exe, mustRead(bin), 0o755}, {"How to use.txt", guide, 0o644}}
		switch t.goos {
		case "darwin":
			files = append(files, entry{"Start GhostChat.command", []byte(macLauncher), 0o755})
		case "linux":
			files = append(files, entry{"start-ghostchat.sh", []byte(linuxLauncher), 0o755})
		}
		out := filepath.Join("dist", t.name+".zip")
		check(writeZip(out, "GhostChat", files))
		st, _ := os.Stat(out)
		fmt.Printf(" → %s (%.1f MB)\n", out, float64(st.Size())/1e6)
	}
	fmt.Println("\nSend each friend the zip for their computer. They unzip it and open the GhostChat folder.")
}

type entry struct {
	name string
	data []byte
	mode fs.FileMode
}

func writeZip(path, dir string, files []entry) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	zw := zip.NewWriter(f)
	for _, e := range files {
		h := &zip.FileHeader{Name: dir + "/" + e.name, Method: zip.Deflate, Modified: time.Now()}
		h.SetMode(e.mode)
		w, err := zw.CreateHeader(h)
		if err != nil {
			return err
		}
		if _, err := w.Write(e.data); err != nil {
			return err
		}
	}
	return zw.Close()
}

func mustRead(p string) []byte {
	b, err := os.ReadFile(p)
	check(err)
	return b
}

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "\nerror:", err)
		os.Exit(1)
	}
}
