package main

import (
	"os"
	"os/exec"
	"path/filepath"
)

func openBrowser(address string) {
	root := os.Getenv("SystemRoot")
	if root == "" {
		return
	}
	command := exec.Command(filepath.Join(root, "System32", "rundll32.exe"), "url.dll,FileProtocolHandler", address)
	if command.Start() == nil {
		go command.Wait()
	}
}
