//go:build unix

package main

import (
	"os"
	"os/exec"
	"testing"
)

func TestClosedProgressPipe(t *testing.T) {
	if root := os.Getenv("SHREWS_PIPE_TEST"); root != "" {
		os.Args = []string{"shrews", "-C", root, "index"}
		main()
		os.Exit(0)
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestClosedProgressPipe$")
	cmd.Env = append(os.Environ(), "SHREWS_PIPE_TEST="+repo(t))
	cmd.Stdout, cmd.Stderr = w, w
	if err := cmd.Run(); err != nil {
		t.Fatalf("index stopped after the reader closed: %v", err)
	}
}
