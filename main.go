// Command godrive browses and uploads to Google Drive from the terminal.
package main

import (
	"fmt"
	"os"

	"github.com/aditya-gupta-dev/godrive/app"
)

func main() {
	a, err := app.New()
	if err != nil {
		fmt.Fprintln(os.Stderr, "godrive:", err)
		os.Exit(1)
	}
	os.Exit(a.Main(os.Args[1:]))
}
