package auth

// Secrets that wait in a session's data (the recovery codes shown once, the
// authenticator secret not yet confirmed) are sealed, so the database holds
// none in plain text, and tied to their session: binding is
// session.Session.Binding, and label says which secret it is.

// SealForSession seals plain for one session.
func (s *Service) SealForSession(label, binding string, plain []byte) (string, error) {
	return s.o.Box.Seal(plain, label+":"+binding)
}

// OpenForSession opens what SealForSession sealed with the same label and
// binding. ok is false for anything else.
func (s *Service) OpenForSession(label, binding, sealed string) (plain []byte, ok bool) {
	plain, err := s.o.Box.Open(sealed, label+":"+binding)
	if err != nil {
		return nil, false
	}
	return plain, true
}
