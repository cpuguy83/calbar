//go:build !darwin

package main

import (
	"io"
	"os"
)

func platformLogWriter() io.Writer {
	return os.Stderr
}
