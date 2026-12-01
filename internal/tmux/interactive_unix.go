//go:build !windows

package tmux

// interactiveRun runs an attaching tmux client. On Unix the client always
// runs directly on the real terminal.
func interactiveRun(args []string) int {
	return runDirect(args)
}
