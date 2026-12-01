//go:build windows

package tmux

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestShQuote(t *testing.T) {
	cases := map[string]string{
		"plain":              `'plain'`,
		"two words":          `'two words'`,
		"it's":               `'it'\''s'`,
		"#{session_name}":    `'#{session_name}'`,
		"$HOME;rm -rf x":     `'$HOME;rm -rf x'`,
		"":                   `''`,
		`C:/msys64/tmux.exe`: `'C:/msys64/tmux.exe'`,
	}
	for in, want := range cases {
		if got := shQuote(in); got != want {
			t.Errorf("shQuote(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestWriteSizeIsAtomicAndParsable(t *testing.T) {
	p := filepath.Join(t.TempDir(), "size")
	writeSize(p, 40, 160)
	writeSize(p, 50, 150)
	b, err := os.ReadFile(p)
	if err != nil || string(b) != "50 150\n" {
		t.Fatalf("size file = %q, %v; want \"50 150\n\"", b, err)
	}
	if _, err := os.Stat(p + ".tmp"); err == nil {
		t.Error("temp file left behind")
	}
}

// relayProg is bash run inside the pty; a few invariants keep it honest.
func TestRelayProgInvariants(t *testing.T) {
	for _, must := range []string{
		"PATH=/usr/bin:$PATH", // inherited PATH is the Windows one
		`exec "$@"`,           // tmux replaces bash, keeping the pid kill -0 watches
		"trap '' TTOU",        // a background stty must not be stopped
		"</dev/null",          // the loop never reads tmux's input
	} {
		if !strings.Contains(relayProg, must) {
			t.Errorf("relayProg lost %q", must)
		}
	}
	if strings.Contains(relayProg, "\r") {
		t.Error("relayProg must be LF-only for bash")
	}
}
