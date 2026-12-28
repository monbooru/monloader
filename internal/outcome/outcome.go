// Package outcome holds the error an item fails with: its code, one of
// monwire/send's, and its message.
package outcome

import (
	"cmp"

	"github.com/monbooru/monwire"
	"github.com/monbooru/monwire/send"
)

type CodedError struct {
	Code  string
	Msg   string
	Files []*CodedError
}

func (e *CodedError) Error() string { return e.Code + ": " + e.Msg }

var labels = map[string]string{
	send.CodeDownloadFailed:      "download failed",
	send.CodeUnsupportedURL:      "URL not supported",
	send.CodeAuthRequired:        "login required",
	send.CodeBlocked:             "blocked by the site",
	send.CodeRateLimited:         "rate limited",
	send.CodeNetworkUnreachable:  "site unreachable",
	monwire.CodeFileTooLarge:     "file too large",
	send.CodeMappingFailed:       "unusable metadata",
	send.CodeMonbooruUnreachable: "monbooru unreachable",
	send.CodeMonbooruRejected:    "refused by monbooru",
	send.CodeHashMismatch:        "source file changed",
	send.CodeAlreadyExists:       "already in monbooru",
	send.CodeWrongType:           "not an image",
	send.CodeHashNotFound:        "no match found",
	send.CodePTRUnavailable:      "PTR is off",
	send.CodePTRSyncing:          "PTR still syncing",
	send.CodePTRAccountRequired:  "PTR account needed",
	send.CodePTRBanned:           "PTR account banned",
}

func Label(code string) string {
	return cmp.Or(labels[code], code)
}
