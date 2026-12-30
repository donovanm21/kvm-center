package main

import (
	"log"
	"os"

	"kvm-center/internal/logline"
)

// Paths, names and messages in the log come from outside.
func init() { log.SetOutput(logline.Writer{W: os.Stderr}) }
