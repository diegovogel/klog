package mail

// NewSendError lets the error mail's tests make the SMTP sender's error.
func NewSendError(err error) error { return &SendError{err} }
