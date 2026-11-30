//go:build !linux

package main

import "log"

// jailed needs Linux namespaces; elsewhere it refuses rather than run unjailed.
func jailed([]string) int {
	log.Print("egressjail: the jail needs Linux user and network namespaces")
	return 125
}

func inner([]string) { log.Fatal("egressjail: the jail needs Linux") }
