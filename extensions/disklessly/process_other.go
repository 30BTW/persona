//go:build !(darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd)

package main

import "os/exec"

// prepareLocalProcess leaves the default cancellation (kill the shell process) on platforms without
// process groups.
func prepareLocalProcess(*exec.Cmd) {}
