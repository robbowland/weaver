package wvr

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

// terminal is a terminal's two ends: what its user types and sees, and what
// a program in it opens.
func terminal(t *testing.T) (user, program *os.File) {
	t.Helper()
	user, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = user.Close() })
	fd := int(user.Fd())
	if err := unix.IoctlSetInt(fd, unix.TIOCPTYGRANT, 0); err != nil {
		t.Fatal(err)
	}
	if err := unix.IoctlSetInt(fd, unix.TIOCPTYUNLK, 0); err != nil {
		t.Fatal(err)
	}
	// The two ends have one minor number, which the program's is named by.
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		t.Fatal(err)
	}
	program, err = os.OpenFile(fmt.Sprintf("/dev/ttys%03d", unix.Minor(uint64(st.Rdev))), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = program.Close() })
	return user, program
}

// A key pressed as a card comes up is the card's: it was thrown away with
// the terminal's answer to where the cursor is, so x then y at typing speed
// closed nothing.
func TestCardTakesKeysTypedAsItComesUp(t *testing.T) {
	cs := []choice{{"y", "close"}, {"n", "keep"}, {"esc", "cancel"}}
	for typed, want := range map[string]int{
		"y\033[5;1R":             0,
		"\033[5;1Ry":             0,
		"R\033[5;1Rn":            1, // no choice's key, though the answer ends in one
		"\033[C\033[5;1R\r":      2,
		"\033[5;1R\033[<0;20;5M": 1, // a click on the second, on the card's row
	} {
		user, program := terminal(t)
		got := make(chan int, 1)
		go func() { got <- choose(program, "", cs, 1) }()
		// It asks for the cursor's row once it reads its keys raw.
		seen := make([]byte, 0, 256)
		for b := make([]byte, 64); !bytes.Contains(seen, []byte("\033[6n")); {
			n, err := user.Read(b)
			if err != nil {
				t.Fatal(err)
			}
			seen = append(seen, b[:n]...)
		}
		go func() { _, _ = io.Copy(io.Discard, user) }()
		if _, err := user.WriteString(typed); err != nil {
			t.Fatal(err)
		}
		if i := <-got; i != want {
			t.Errorf("%q: choice %d, want %d", typed, i, want)
		}
	}
}
