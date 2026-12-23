//go:build !unix

package nodecmd

func handleStdioSIGPIPE() func() { return func() {} }
