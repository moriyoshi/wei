// Command ts-echo is a tiny TCP service for the trial, uploaded into a machine:
// ts-echo echo|sum ADDR.
package main

import (
	"fmt"
	"io"
	"net"
	"os"
)

func main() {
	ln, err := net.Listen("tcp", os.Args[2])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			switch os.Args[1] {
			case "echo":
				_, _ = io.Copy(c, c)
			case "sum": // reads to the end of the input, then answers: shows the half-close arrives
				n, _ := io.Copy(io.Discard, c)
				fmt.Fprintf(c, "got %d bytes\n", n)
			}
		}()
	}
}
