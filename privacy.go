package main

import (
	"io"
	"regexp"
	"strings"
)

var privatePattern = regexp.MustCompile(`(?i)https?://[^\s"<>]+|(?:#start=|[?&]t=|x-token[:=]\s*)[^\s]+|/Users/[^\s]+|\x1b\[[0-9;]*[a-z]`)

func safeText(v string) string {
	return privatePattern.ReplaceAllString(strings.ToValidUTF8(v, "?"), "[已隐藏]")
}

type privateWriter struct{ out io.Writer }

func (w privateWriter) Write(p []byte) (int, error) {
	_, err := io.WriteString(w.out, safeText(string(p)))
	return len(p), err
}
