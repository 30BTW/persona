package node

// signingExecutable is the program file whose signature the probe inspects: the resolved exe when known, else the
// spelling the process was started as (the update target field uses the same precedence in info).
func (n *Node) signingExecutable() string {
	if n.exe != "" {
		return n.exe
	}
	return n.bin
}
