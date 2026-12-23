package postgres

// FailNextAppend makes the next AppendEntry insert its journal rows and
// then fail with err before touching balances. Test hook for atomicity.
func (s *LedgerStore) FailNextAppend(err error) {
	s.hooks.mu.Lock()
	defer s.hooks.mu.Unlock()
	s.hooks.failNext = err
}
