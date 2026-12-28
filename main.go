package main

import (
	"os"
	"os/signal"
	"syscall"
)

func main() {
	// Let the CLI report a write failure when stdout or stderr is a closed pipe.
	signal.Ignore(syscall.SIGPIPE)
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
