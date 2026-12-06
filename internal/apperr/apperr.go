// Package apperr defines the typed errors of gh-stars and their exit codes.
package apperr

import (
	"context"
	"errors"
	"fmt"
)

// Code is the stable error code reported to agents.
type Code string

// Error codes. They are part of the agent contract (PLAN.md section 10).
const (
	Usage        Code = "usage"
	BadQuery     Code = "bad_query"
	NotSynced    Code = "not_synced"
	NotFound     Code = "not_found"
	Auth         Code = "auth"
	RateLimited  Code = "rate_limited"
	Network      Code = "network"
	API          Code = "api"
	Busy         Code = "busy"
	NoEngine     Code = "no_engine"
	EngineFailed Code = "engine_failed"
	Service      Code = "service"
	Unsupported  Code = "unsupported"
	Internal     Code = "internal"
	Interrupted  Code = "interrupted"
)

// Error is an error with a code, a hint for the user and an exit status.
type Error struct {
	Code       Code
	Message    string
	Hint       string
	Detail     string
	RetryAfter int // seconds; only for RateLimited
	Err        error
}

func (e *Error) Error() string {
	if e.Err != nil && e.Message == "" {
		return e.Err.Error()
	}
	return e.Message
}

func (e *Error) Unwrap() error { return e.Err }

// New returns an error with a code and a formatted message.
func New(code Code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// Wrap returns an error with a code that wraps err; the message is err's text.
func Wrap(code Code, err error) *Error {
	return &Error{Code: code, Message: err.Error(), Err: err}
}

// WithHint sets the hint and returns e.
func (e *Error) WithHint(hint string) *Error {
	e.Hint = hint
	return e
}

// WithDetail sets the detail and returns e.
func (e *Error) WithDetail(detail string) *Error {
	e.Detail = detail
	return e
}

// As converts any error to *Error. Context cancellation becomes Interrupted;
// any other untyped error becomes Internal.
func As(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	if errors.Is(err, context.Canceled) {
		return &Error{Code: Interrupted, Message: "interrupted", Err: err}
	}
	return Wrap(Internal, err)
}

// Is reports whether err carries the given code.
func Is(err error, code Code) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == code
}

// Exit returns the process exit status for a code.
func Exit(code Code) int {
	switch code {
	case Usage, BadQuery:
		return 2
	case NotSynced:
		return 3
	case Auth:
		return 4
	case RateLimited:
		return 5
	case NoEngine, EngineFailed:
		return 6
	case NotFound:
		return 7
	case Busy:
		return 8
	case Network, API:
		return 9
	case Service, Unsupported:
		return 10
	case Interrupted:
		return 130
	default:
		return 1
	}
}
