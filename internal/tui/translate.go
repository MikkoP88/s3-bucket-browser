package tui

import (
	"errors"

	"github.com/MikkoP88/s3-bucket-browser/internal/tui/i18n"
)

// ── the face's words on the frame ───────────────────────────────────────────
//
// Every sentence the face shows is a translation (i18nlaw_test.go pins
// that no English literal reaches a sink). The service's own texts —
// pkg/api's errors, the exit reason, the event log's lines — are English
// in both faces and reach the frame as they are. A refusal the face
// itself made is a faceError: its sentence is a translation key, shown in
// the seated language on the frame (faceText) and read in English
// through Error() — the logs, the service's error chains and the tests.

// faceError is a refusal the face made: the sentence's key with its
// arguments, and the error it wraps when it answers one.
type faceError struct {
	key   string
	args  []any
	cause error
}

// faceRefusal builds the face's own refusal: a translation key and its
// name, value arguments (the grammar of i18n.T).
func faceRefusal(key string, args ...any) *faceError {
	return &faceError{key: key, args: args}
}

// Error is the English sentence (the logs' and the tests' language),
// the cause's text after it when there is one.
func (e *faceError) Error() string {
	msg := i18n.En(e.key, e.args...)
	if e.cause != nil {
		return msg + ": " + e.cause.Error()
	}
	return msg
}

// wrap returns the refusal answering a cause (the face's sentence names
// the refusal; the cause stays on the chain for errors.Is).
func (e *faceError) wrap(cause error) *faceError {
	c := *e
	c.cause = cause
	return &c
}

// Unwrap keeps the cause on the chain.
func (e *faceError) Unwrap() error { return e.cause }

// faceText is an error's text for the frame: a refusal of the face's own
// in the seated language, any other error as the service wrote it.
func faceText(err error) string {
	if err == nil {
		return ""
	}
	var fe *faceError
	if errors.As(err, &fe) {
		msg := i18n.T(fe.key, fe.args...)
		if fe.cause != nil {
			return msg + ": " + fe.cause.Error()
		}
		return msg
	}
	return err.Error()
}
