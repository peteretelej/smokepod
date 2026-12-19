// A version-compatible binary with no check command.
package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		if err := os.WriteFile(os.Getenv("QUERY_MARK"), nil, 0600); err != nil {
			os.Exit(3)
		}
		fmt.Println("smokepod version 2.0.0-ci.1 (old build)")
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "check" && os.Args[2] == "--help" {
		fmt.Println("unknown command")
		return
	}
	fmt.Println("unexpected invocation")
	os.Exit(3)
}
