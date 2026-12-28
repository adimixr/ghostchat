//go:build windows

package main

import "golang.org/x/sys/windows"

// enableANSI turns on colour and cursor codes in older Windows consoles
// (Windows Terminal already supports them).
func enableANSI() {
	for _, h := range []windows.Handle{windows.Stdout, windows.Stderr} {
		var mode uint32
		if windows.GetConsoleMode(h, &mode) == nil {
			_ = windows.SetConsoleMode(h, mode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING)
		}
	}
}
