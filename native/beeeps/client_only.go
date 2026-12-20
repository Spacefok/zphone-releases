//go:build zphone_client

package main

import "os"

// Packaged helpers must never start the server or the measurement harness.
func runLab(profile) { os.Exit(2) }
