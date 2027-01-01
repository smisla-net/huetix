package gateway

import (
	"errors"
	"testing"

	"golang.org/x/sys/unix"
)

func TestBSCProjectWindowFullSinkDropsWholeObservation(t *testing.T) {
	pipe := [2]int{}
	if err := unix.Pipe2(pipe[:], unix.O_NONBLOCK|unix.O_CLOEXEC); err != nil {
		t.Fatal(err)
	}
	defer unix.Close(pipe[0])
	defer unix.Close(pipe[1])
	payload := make([]byte, 4096)
	for {
		if _, err := unix.Write(pipe[1], payload); err != nil {
			if !errors.Is(err, unix.EAGAIN) {
				t.Fatal(err)
			}
			break
		}
	}
	const observation = "huetix_bsc_project_window test"
	n, err := bscProjectWindowSink(pipe[1]).Write([]byte(observation))
	if n > 0 || !errors.Is(err, unix.EAGAIN) {
		t.Fatal("a full FIFO accepted part of an observation", n, err)
	}
}
