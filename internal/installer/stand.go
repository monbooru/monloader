package installer

import "errors"

// Stand says whether an entry can be installed or updated where it is asked
// for, and why not. The registry page and the jobs both read it.
type Stand int

const (
	Ready Stand = iota
	Current
	Unsigned
	NoBuild
	ByHand
	OldMonbooru
	NeedsMonbooru
	MustStop
	OldMonworker
	Offline
	Paused
	ReadOnly
	NeedsToken
	NoSpace
)

var (
	errOutOfDate  = errors.New("the registry's signed list is out of date")
	errNeedsToken = errors.New("it needs a Hugging Face token: set one in the options")
)
