// Package fault holds the errors a caller can act on. Any other error means the server failed.
package fault

// Kind says what went wrong in general. The HTTP layer picks the status from it.
type Kind int

const (
	Malformed    Kind = iota // the request can't be read
	Unauthorized             // the caller isn't signed in
	Invalid                  // the request can be read, but a value breaks a rule
	NotFound
	Conflict
	TooLarge
)

// Fault is an error with a code that clients see and rely on.
type Fault struct {
	Kind Kind
	Code string
}

func New(kind Kind, code string) Fault { return Fault{kind, code} }

func (f Fault) Error() string { return f.Code }

// Faults that every part of the API can return.
var (
	InvalidRequest = New(Malformed, "INVALID_REQUEST")
	InvalidLogin   = New(Unauthorized, "INVALID_LOGIN")
)
