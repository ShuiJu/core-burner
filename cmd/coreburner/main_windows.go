package main

import (
	"os"

	"core-burner/internal/gui"
)

func main() {
	if err := gui.Run(); err != nil {
		os.Exit(1)
	}
}
