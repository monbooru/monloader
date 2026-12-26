package api

import (
	"net/http"

	"github.com/monbooru/moncore/httpx"
	"github.com/monbooru/monwire"
)

// The error payload's code values monwire does not spell: clients branch
// on them and the OpenAPI text quotes them, so never respell one.
const (
	errBudgetExhausted = "budget_exhausted"
	errAlreadyRunning  = "already_running"
	errAccountExists   = "account_exists"
	errPTRVelocity     = "ptr_velocity"
	errPTRError        = "ptr_error"
	errNotRescindable  = "not_rescindable"
	errSaveFailed      = "save_failed"
)

func NotFound(w http.ResponseWriter) {
	httpx.WriteError(w, http.StatusNotFound, monwire.CodeNotFound, "not found")
}
