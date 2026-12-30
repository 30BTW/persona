//persona:layer contract
package recordwire

// PendingWrite is one unacknowledged state write returned for one reconciliation pass.
type PendingWrite struct {
	Session string
	Version uint64
	Payload []byte
}
