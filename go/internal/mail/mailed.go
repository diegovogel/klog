package mail

import (
	"errors"
	"fmt"
	"net/textproto"
	"strconv"
	"strings"
)

// What an error mail may not carry of an error from sending mail
// (EmailLogHandler::messageWithoutValues): a refused address, which a mail
// server's reply names and the mailer quotes. Both errors here keep it in
// their own text, for the log, and give the mail another one.

// mailedForm is an error that has a form safe to mail.
type mailedForm interface{ Mailed() string }

// AddressError is an address the mailer cannot use. errors.Is finds
// ErrAddress in it.
type AddressError struct{ Address string }

func (e *AddressError) Error() string { return fmt.Sprintf("%v %q", ErrAddress, e.Address) }
func (e *AddressError) Unwrap() error { return ErrAddress }

// Mailed names no address.
func (e *AddressError) Mailed() string { return ErrAddress.Error() + ` "[address]"` }

// SendError is a failed SMTP conversation.
type SendError struct{ err error }

func (e *SendError) Error() string { return e.err.Error() }
func (e *SendError) Unwrap() error { return e.err }

// inServerLog follows a mailed error that was cut.
const inServerLog = " The full error is in the server log."

// Mailed is withoutServerReply: the reply's code without its text, and only
// what kind of error it was when an "@" is left.
func (e *SendError) Mailed() string {
	full := e.err.Error()
	text := full
	var reply *textproto.Error
	var garbled textproto.ProtocolError
	switch {
	case errors.As(e.err, &reply):
		text = strings.ReplaceAll(text, reply.Error(), strconv.Itoa(reply.Code))
	case errors.As(e.err, &garbled): // it quotes the line the server sent
		text = strings.ReplaceAll(text, garbled.Error(), "unreadable reply")
	}
	if strings.Contains(text, "@") {
		text = fmt.Sprintf("mail: smtp: %T", rootCause(e.err))
	}
	if text == full {
		return full
	}
	return strings.TrimSuffix(text, ".") + "." + inServerLog
}

// rootCause is the last error err wraps, following the last of a joined one.
func rootCause(err error) error {
	for range maxChain {
		switch x := err.(type) {
		case interface{ Unwrap() error }:
			if next := x.Unwrap(); next != nil {
				err = next
				continue
			}
		case interface{ Unwrap() []error }:
			if all := x.Unwrap(); len(all) > 0 {
				err = all[len(all)-1]
				continue
			}
		}
		break
	}
	return err
}
