package main

import (
	"log"
	"testing"

	"kvm-center/internal/logline"
)

func TestLogEntriesCannotBeForged(t *testing.T) {
	if _, ok := log.Writer().(logline.Writer); !ok {
		t.Errorf("the log is written to a %T", log.Writer())
	}
}
