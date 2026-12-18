package main

import "os"

func native(args []string) {
	if args[0] == "wide" {
		os.Exit(513)
	}
	os.Exit(99)
}
