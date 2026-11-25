package update

import (
	"errors"
	"os"
	"os/exec"
	"os/signal"
)

// Relaunch runs the installed binary in the same console and exits with its
// result. Windows cannot replace a process, and waiting keeps the window opened
// by a double click alive. It only returns on failure.
func Relaunch(args []string, env ...string) error {
	target, err := Executable()
	if err != nil {
		return err
	}
	command := exec.Command(target, args...)
	command.Env = append(os.Environ(), env...)
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, os.Stdout, os.Stderr
	// Ctrl+C reaches both processes; the child performs the shutdown.
	signal.Ignore(os.Interrupt)
	if err := command.Start(); err != nil {
		return errors.New("a atualização foi instalada. Abra o Tecnomail novamente")
	}
	err = command.Wait()
	if exit := new(exec.ExitError); errors.As(err, &exit) {
		os.Exit(exit.ExitCode())
	}
	if err != nil {
		return err
	}
	os.Exit(0)
	return nil
}
