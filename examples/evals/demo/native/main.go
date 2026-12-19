// Native equivalents of the two shell scripts for hosts without /bin/sh.
package main

import (
	"fmt"
	"os"
)

var version = "1.0"

func main() {
	var command string
	if len(os.Args) > 1 {
		command = os.Args[1]
	}
	switch command {
	case "greet":
		name := "world"
		if len(os.Args) > 2 && os.Args[2] != "" {
			name = os.Args[2]
		}
		fmt.Println("hello,", name)
	case "version":
		fmt.Println("app", version)
	default:
		if version == "1.0" {
			fmt.Println("usage: app.sh greet|version [name]")
		} else {
			fmt.Println("usage: app.sh <command> [name]")
		}
		os.Exit(1)
	}
}
