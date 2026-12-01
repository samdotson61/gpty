//go:build windows

package tmux

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf16"

	"golang.org/x/sys/windows"

	"github.com/samdotson61/gpty/internal/platform"
)

// interactiveRun runs an attaching tmux client for Windows.
//
// tmux's server opens the client's terminal BY NAME (the client sends its tty
// path, e.g. /dev/cons4). From an ELEVATED console that open fails with
// "open terminal failed: not a terminal": the server is almost always running
// at normal integrity (a Claude session's gpty MCP starts it in the
// background), and Windows blocks lower-integrity processes from attaching to
// a higher-integrity console. Windows Terminal with "elevate": true makes
// every tab elevated, so plain `tmux`/`gmux` failed in every tab there —
// diagnosed live 2026-12-01 (raw MSYS2 tmux fails identically; non-elevated
// consoles, and a server started from the elevated tab itself, both work).
//
// When elevated, the client runs inside a cygwin pty allocated by script(1)
// instead: the server opens /dev/ptyN, a cygwin object it can reach. See
// runRelayed for how input and window size cross over. Nothing crosses the
// integrity boundary that the user didn't initiate: the elevated side opens
// the channel, and pane shells keep the server's integrity as they always
// have. Non-elevated consoles keep the direct path, which has always worked.
// GPTY_NO_PTY_WRAP=1 forces direct; GPTY_FORCE_PTY_WRAP=1 forces the relay
// (diagnostics and tests).
func interactiveRun(args []string) int {
	force := os.Getenv("GPTY_FORCE_PTY_WRAP") == "1"
	if os.Getenv("GPTY_NO_PTY_WRAP") == "1" || (!force && !platform.Elevated()) {
		return runDirect(args)
	}
	script, bash := platform.MSYSTool("script"), platform.MSYSTool("bash")
	if script == "" || bash == "" {
		return runDirect(args) // no script(1)/bash: direct attempt, as before
	}
	in, out := windows.Handle(os.Stdin.Fd()), windows.Handle(os.Stdout.Fd())
	cols, rows, ok := consoleSize(out)
	var mode uint32
	if !ok || windows.GetConsoleMode(in, &mode) != nil {
		return runDirect(args) // not a console (redirected): nothing to relay
	}
	return runRelayed(script, args, in, out, mode, cols, rows)
}

// relayProg runs inside the pty session as a bash script. $1 is the size file gmux
// keeps current; the rest is the tmux command line. It applies the initial
// size before tmux starts, then a background loop re-applies it whenever the
// file changes. stty on the session's own pty makes cygwin signal SIGWINCH to
// the tmux client, which tells the server — the normal Unix resize path.
// Everything in the loop is a bash builtin (read -t on a private fifo is the
// sleep), so it spawns a process only when the size actually changes.
// PATH gains /usr/bin because the inherited one is the Windows PATH.
const relayProg = `PATH=/usr/bin:$PATH
f=$1; shift
tt=$(tty)
cur=
apply() {
  local r c
  read -r r c < "$f" 2>/dev/null || return
  [ -n "$c" ] || return
  [ "$r $c" = "$cur" ] && return
  stty -F "$tt" rows "$r" cols "$c" 2>/dev/null && cur="$r $c"
}
apply
me=$$
(
  trap '' TTOU
  if mkfifo "$f.w" 2>/dev/null && { exec 9<>"$f.w"; } 2>/dev/null; then
    rm -f "$f.w"; nap() { read -t 0.2 -u 9 _; }
  else
    rm -f "$f.w"; nap() { sleep 0.3; }
  fi
  while kill -0 "$me" 2>/dev/null; do nap; apply; done
) </dev/null >/dev/null 2>&1 &
exec "$@"`

// runRelayed attaches through script(1) with gmux in the middle:
//
//   - script's stdin is a PIPE fed by gmux. script then never reads the
//     console's size (on cygwin it misses console resizes and would reset the
//     pty to the stale size) and never touches console modes; gmux puts the
//     console in raw VT input mode itself and forwards keystrokes, read as
//     UTF-16 so any Unicode input survives.
//   - script's stdout/stderr ARE the console: output goes through cygwin's
//     console path exactly as with a direct attach.
//   - gmux polls the console size and keeps a small file current; relayProg,
//     inside the pty session, applies it.
func runRelayed(script string, args []string, in, out windows.Handle, oldMode uint32, cols, rows int) int {
	base := filepath.Join(os.TempDir(), fmt.Sprintf("gmux-%d", os.Getpid()))
	sizeFile, progFile := base+".size", base+".sh"
	writeSize(sizeFile, rows, cols)
	defer os.Remove(sizeFile)
	// The program travels as a file: newlines don't survive the Windows ->
	// cygwin command line (script rejects the argument), simple quoted
	// tokens do.
	if os.WriteFile(progFile, []byte(relayProg+"\n"), 0o644) != nil {
		return runDirect(args)
	}
	defer os.Remove(progFile)

	inner := []string{"/usr/bin/bash", shQuote(filepath.ToSlash(progFile)),
		shQuote(filepath.ToSlash(sizeFile)),
		shQuote(filepath.ToSlash(platform.Bin())), "-u"}
	for _, a := range args {
		inner = append(inner, shQuote(a))
	}
	// -q quiet, -f flush, -e propagate tmux's exit code, -c run via sh.
	c := exec.Command(script, "-qfec", strings.Join(inner, " "), "/dev/null")
	// noglob keeps cygwin from brace-expanding script's own argv (format
	// strings like #{session_name}); the client is on a cygwin pty, so the
	// old noglob/pcon concern for attaching clients doesn't apply.
	c.Env = platform.Env(false)
	c.Stdout, c.Stderr = os.Stdout, os.Stderr
	stdin, err := c.StdinPipe()
	if err != nil {
		return runDirect(args)
	}

	raw := oldMode&^(windows.ENABLE_LINE_INPUT|windows.ENABLE_ECHO_INPUT|windows.ENABLE_PROCESSED_INPUT) |
		windows.ENABLE_VIRTUAL_TERMINAL_INPUT
	if err := windows.SetConsoleMode(in, raw); err != nil {
		return runDirect(args)
	}
	defer windows.SetConsoleMode(in, oldMode)

	if err := c.Start(); err != nil {
		return runDirect(args)
	}
	done := make(chan struct{})
	go relayInput(in, stdin)
	go func() {
		lastC, lastR := cols, rows
		t := time.NewTicker(150 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				if c2, r2, ok := consoleSize(out); ok && (c2 != lastC || r2 != lastR) {
					writeSize(sizeFile, r2, c2)
					lastC, lastR = c2, r2
				}
			}
		}
	}()
	err = c.Wait()
	close(done)
	return exitCode(err)
}

// relayInput forwards console keystrokes (raw VT input mode) to w. It reads
// UTF-16 via ReadConsoleW — not os.Stdin.Read, which maps a leading Ctrl-Z
// to EOF — and carries a split surrogate pair over to the next read.
func relayInput(in windows.Handle, w io.WriteCloser) {
	defer w.Close()
	buf := make([]uint16, 1024)
	var pending []uint16
	for {
		var n uint32
		if err := windows.ReadConsole(in, &buf[0], uint32(len(buf)), &n, nil); err != nil {
			return
		}
		units := append(pending, buf[:n]...)
		pending = nil
		if k := len(units); k > 0 && utf16.IsSurrogate(rune(units[k-1])) && units[k-1] < 0xDC00 {
			pending = []uint16{units[k-1]} // high surrogate: wait for its pair
			units = units[:k-1]
		}
		if len(units) == 0 {
			continue
		}
		if _, err := io.WriteString(w, string(utf16.Decode(units))); err != nil {
			return
		}
	}
}

// consoleSize returns the visible window size of the console behind h.
func consoleSize(h windows.Handle) (cols, rows int, ok bool) {
	var info windows.ConsoleScreenBufferInfo
	if windows.GetConsoleScreenBufferInfo(h, &info) != nil {
		return 0, 0, false
	}
	cols = int(info.Window.Right-info.Window.Left) + 1
	rows = int(info.Window.Bottom-info.Window.Top) + 1
	return cols, rows, cols > 0 && rows > 0
}

// writeSize replaces the size file atomically so the in-session reader never
// sees a half-written line.
func writeSize(path string, rows, cols int) {
	tmp := path + ".tmp"
	if os.WriteFile(tmp, []byte(fmt.Sprintf("%d %d\n", rows, cols)), 0o644) == nil {
		_ = os.Rename(tmp, path)
	}
}

// shQuote single-quotes s for sh: nothing inside single quotes expands, and
// an embedded single quote is closed, backslash-escaped, and reopened.
func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
