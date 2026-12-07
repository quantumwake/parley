//go:build !linux

package main

import (
	"fmt"
	"os"
)

// netnsMain exists only on Linux; elsewhere the sandbox never calls it.
func netnsMain([]string) int {
	fmt.Fprintln(os.Stderr, "__netns is Linux only")
	return 2
}
