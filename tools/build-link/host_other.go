//go:build !windows

package main

import (
	"fmt"
	"io"
)

func runRound(_ Config, _, stderr io.Writer) int {
	fmt.Fprintln(stderr, notWindows)
	return 2
}
