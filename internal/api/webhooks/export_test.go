package webhooks

// VersionReads is how many times the store read the table's version.
func (s *Store) VersionReads() int64 { return s.reads.Load() }
