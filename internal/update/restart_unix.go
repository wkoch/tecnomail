//go:build !windows

package update

import (
	"errors"
	"os"
	"syscall"
)

// Relaunch replaces this process with the installed binary, keeping the
// terminal, arguments and process ID. It only returns on failure.
func Relaunch(args []string, env ...string) error {
	target, err := Executable()
	if err != nil {
		return err
	}
	if err := syscall.Exec(target, append([]string{target}, args...), append(os.Environ(), env...)); err != nil {
		return errors.New("a atualização foi instalada. Abra o Tecnomail novamente")
	}
	return nil
}
