// Package logline keeps text from outside from looking like log entries.
package logline

import (
	"bytes"
	"fmt"
	"io"
	"unicode"
)

// Writer is an output for a log.Logger, which writes each entry with one call.
// Only an entry begins at the start of a line: further lines of it, such as
// those of a stack trace, are indented. Other control characters are written as
// escapes, so they reach neither a terminal nor a program that reads the log.
type Writer struct{ W io.Writer }

func (w Writer) Write(entry []byte) (int, error) {
	text, end := bytes.CutSuffix(entry, []byte("\n"))
	control := func(r rune) bool { return r != '\t' && unicode.IsControl(r) }
	if !bytes.ContainsFunc(text, control) {
		return w.W.Write(entry)
	}
	var out bytes.Buffer
	for _, r := range string(text) {
		switch {
		case r == '\n':
			out.WriteString("\n\t")
		case control(r):
			fmt.Fprintf(&out, `\u%04x`, r)
		default:
			out.WriteRune(r)
		}
	}
	if end {
		out.WriteByte('\n')
	}
	if _, err := w.W.Write(out.Bytes()); err != nil {
		return 0, err
	}
	return len(entry), nil
}
