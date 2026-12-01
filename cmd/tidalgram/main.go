package main

import (
	"os"

	"github.com/xeptore/tidalgram/internal/command"
)

func main() {
	os.Exit(command.Run(os.Args))
}
