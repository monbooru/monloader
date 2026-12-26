// Package outcome holds the error an item fails with: its code, one of
// monwire/send's, and its message.
package outcome

type CodedError struct {
	Code string
	Msg  string
}

func (e *CodedError) Error() string { return e.Code + ": " + e.Msg }
