//go:build windows

package platform

import (
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

const listSep = ";"

// MSYSTool returns the path of an MSYS2 utility (e.g. "script") from the SAME
// msys installation as the tmux we drive, or "" if none is found. Mixing two
// cygwin runtimes (e.g. a runner image's C:\msys64 plus an action-installed
// msys) gives a pty one runtime only half-understands, so tmux's own bin dir
// wins, then MSYS2_ROOT, then the default install.
func MSYSTool(name string) string {
	candidates := []string{filepath.Join(filepath.Dir(Bin()), name+".exe")}
	if root := os.Getenv("MSYS2_ROOT"); root != "" {
		candidates = append(candidates, filepath.Join(root, `usr\bin`, name+".exe"))
	}
	candidates = append(candidates, filepath.Join(`C:\msys64\usr\bin`, name+".exe"))
	for _, c := range candidates {
		if fi, err := os.Stat(c); err == nil && fi.Mode().IsRegular() {
			return c
		}
	}
	return ""
}

// Elevated reports whether this process runs with an elevated (Administrator)
// token. A tmux server started at normal integrity — the usual case, since
// agents start it in the background — cannot open an elevated console
// (Windows blocks lower-integrity processes from attaching to it), so
// attaching clients need a different route when this is true.
func Elevated() bool {
	return windows.GetCurrentProcessToken().IsElevated()
}

// defaultBin locates the MSYS2 tmux. Override the root with MSYS2_ROOT, or the
// binary directly with GPTY_TMUX. There is no native Windows tmux — this is the
// cygwin-runtime tmux.exe that `gpty setup` / install.ps1 install.
func defaultBin() string {
	root := os.Getenv("MSYS2_ROOT")
	if root == "" {
		root = `C:\msys64`
	}
	return filepath.Join(root, `usr\bin\tmux.exe`)
}

// executableIn returns dir\name.exe if it exists (tmux on Windows is always
// the MSYS2 tmux.exe; no PATHEXT subtleties apply).
func executableIn(dir, name string) string {
	p := filepath.Join(dir, name+".exe")
	if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() {
		return p
	}
	return ""
}

// osEnv ports wmux's buildEnv. It always sets a UTF-8 locale and prepends the
// exe dir + tmux dir to PATH, then applies MSYS=noglob ONLY for non-interactive
// commands.
//
// Why noglob is conditional: in the wmux era MSYS=noglob was observed to
// disable Cygwin's pseudo-console (pcon), making an interactive tmux CLIENT
// die with "open terminal failed: not a terminal". Live testing on the
// current MSYS2 runtime (2026-06, tmux 3.6a) shows attach now works fine
// under noglob — the split is kept as defense for older runtimes, not as a
// present-day fact. Only commands that pass tmux FORMAT strings as args —
// which Cygwin would otherwise brace-expand, #{x} -> #x — need noglob
// (interactive=false); attach/new (interactive=true) run WITHOUT it. Any
// inherited MSYS is stripped first so we fully control it.
func osEnv(interactive bool) []string {
	env := os.Environ()
	kept := env[:0]
	for _, e := range env {
		if !strings.HasPrefix(e, "MSYS=") {
			kept = append(kept, e)
		}
	}
	env = kept
	if !interactive {
		env = setEnv(env, "MSYS", "noglob")
	}
	env = ensureUTF8(env)
	env = pathWith(env, exeDir(), filepath.Dir(Bin()))
	return env
}
