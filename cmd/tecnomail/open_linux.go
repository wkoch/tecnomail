package main

import (
	"os"
	"os/exec"
)

func openBrowser(address string) {
	if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		return
	}
	command := exec.Command("xdg-open", address)
	if command.Start() == nil {
		go command.Wait()
	}
}
