package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"testing"
)

func TestConsoleFrameSizes(t *testing.T) {
	frame := func(size uint64, payload []byte) *bufio.Reader {
		b := binary.BigEndian.AppendUint64([]byte{0x82, 127}, size)
		return bufio.NewReader(bytes.NewReader(append(b, payload...)))
	}
	for _, size := range []uint64{maxWSFrame + 1, 1 << 40, 1 << 63, 1<<64 - 1} {
		if _, _, err := readWSFrame(frame(size, nil)); err == nil {
			t.Errorf("a frame of %d bytes was accepted", size)
		}
	}
	pasted := bytes.Repeat([]byte("x"), 100<<10)
	if got, _, err := readWSFrame(frame(uint64(len(pasted)), pasted)); err != nil || !bytes.Equal(got, pasted) {
		t.Errorf("a frame of 100 KB: %d bytes, %v", len(got), err)
	}
}
