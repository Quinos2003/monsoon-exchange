package domain

// Receipt confirms a posted journal entry. Replayed is true when the
// idempotency key had already been posted with the same payload and nothing
// new was written.
//
// Seq identifies the entry. It is unique and increases along any one
// caller's sequential history, but it is neither gap-free (aborted
// transactions burn values) nor in commit order under concurrency. Nothing
// may tail the journal by Seq without a gap-safe reader.
type Receipt struct {
	Seq      int64
	Replayed bool
}
