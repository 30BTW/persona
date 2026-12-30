package assistant

// TurnChain is the recovery the turn of a process belongs to. A process only tells one chain from another.
type TurnChain interface{ TurnChain() }
