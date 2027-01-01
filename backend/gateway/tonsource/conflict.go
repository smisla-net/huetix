package tonsource

// SavedCursorConflict carries affirmative, fully validated source evidence
// conflicting with a requested saved checkpoint, not missing/pruned history.
// A worker must compare Expected with its current durable cursor before
// quarantining; the adapter never writes an incident.
type SavedCursorConflict struct {
	Expected, Actual Cursor
	Observed         Transaction
	// ViaPredecessor means Observed.Prev was the alternate at the saved LT.
	// Otherwise Observed.Cursor itself provides the conflicting identity.
	ViaPredecessor bool
}

func (*SavedCursorConflict) Error() string { return ErrHistoryConflict.Error() }
func (*SavedCursorConflict) Unwrap() error { return ErrHistoryConflict }

func conflictingSaved(expected Cursor, observed Transaction, viaPrev bool) error {
	actual := observed.Cursor
	if viaPrev {
		actual = observed.Prev
	}
	if !observed.finalized || expected.Empty() || !expected.valid() || !actual.valid() ||
		actual.LT != expected.LT || actual.Hash == expected.Hash {
		return ErrHistoryConflict
	}
	return &SavedCursorConflict{Expected: expected, Actual: actual, Observed: observed, ViaPredecessor: viaPrev}
}
