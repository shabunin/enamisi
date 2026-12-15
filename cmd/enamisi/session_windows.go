//go:build windows

package main

import "errors"

// A session has no terminal of its own, which this program does not do on Windows yet.
const sessionsHere = false

var errNoSessions = errors.New("sessions are not available on Windows")

func ownedAlone(string) error                                   { return errNoSessions }
func refused(error) bool                                        { return false }
func startSessionServer(string, string, string, int, int) error { return errNoSessions }
func runSessionServer([]string) int                             { return 1 }
