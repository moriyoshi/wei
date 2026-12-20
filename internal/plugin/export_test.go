package plugin

import "time"

// ForgetDiskProbe makes the next look at the pool a new one (the answer is kept for half a minute).
func (s *Service) ForgetDiskProbe() {
	s.diskMu.Lock()
	s.diskKnow = false
	s.diskMu.Unlock()
}

// SetDiskGuessEvery makes the pool's use be read this often (before any plugin is turned on).
func (s *Service) SetDiskGuessEvery(d time.Duration) { s.o.DiskGuessEvery = d }
