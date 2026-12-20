package term

import (
	"bufio"
	"errors"
	"os"
	"strings"
	"testing"
)

func TestReadLine(t *testing.T) {
	r := bufio.NewReader(strings.NewReader("xoxb-one\r\nxapp-two\nlast"))
	for _, want := range []string{"xoxb-one", "xapp-two", "last"} {
		got, err := ReadLine(r)
		if err != nil || got != want {
			t.Fatalf("ReadLine = %q, %v; want %q", got, err, want)
		}
	}
	if _, err := ReadLine(r); err == nil {
		t.Fatal("no error at the end")
	}
	long := bufio.NewReader(strings.NewReader(strings.Repeat("x", maxLine+1) + "\n"))
	if _, err := ReadLine(long); !errors.Is(err, ErrTooLong) {
		t.Fatalf("a long line: %v", err)
	}
}

// A pipe is not a terminal: ReadSecret reads it as a line.
func TestReadSecretFromAPipe(t *testing.T) {
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	go func() { pw.WriteString("xoxb-secret\n"); pw.Close() }()
	if IsTerminal(pr) {
		t.Fatal("a pipe is a terminal")
	}
	got, err := ReadSecret(pr, bufio.NewReader(pr))
	if err != nil || got != "xoxb-secret" {
		t.Fatalf("ReadSecret = %q, %v", got, err)
	}
}
