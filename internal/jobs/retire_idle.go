package jobs

// HasActiveExecutions includes killed jobs that have not actually returned.
// This is a snapshot, not a substitute for Stop followed by WaitStopped.
func (m *Manager) HasActiveExecutions() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.active) != 0
}
