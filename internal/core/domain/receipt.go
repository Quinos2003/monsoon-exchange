package domain

// Receipt confirms a posted journal entry. Seq is the entry's position in the
// journal. Replayed is true when the idempotency key had already been posted
// with the same payload and nothing new was written.
type Receipt struct {
	Seq      int64
	Replayed bool
}
