//go:build !unix

package nodecmd

func runStdioSIGPIPETestChild() (int, bool) { return 0, false }
