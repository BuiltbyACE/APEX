package domain

import (
	"errors"
	"fmt"
)

type ErrorCode string

const (
	CodeInvalidInput    ErrorCode = "INVALID_INPUT"
	CodeNotFound        ErrorCode = "NOT_FOUND"
	CodeForbidden       ErrorCode = "FORBIDDEN"
	CodeConflict        ErrorCode = "CONFLICT"
	CodeMissingOps      ErrorCode = "MISSING_OPERATIONS"
	CodeTransferNeeded  ErrorCode = "TRANSFER_REQUIRED"
	CodeAlreadyClosed   ErrorCode = "SESSION_CLOSED"
)

type Error struct {
	Code    ErrorCode `json:"code"`
	Message string    `json:"message"`
	Details any       `json:"details,omitempty"`
}

func (e *Error) Error() string { return fmt.Sprintf("%s: %s", e.Code, e.Message) }

func newError(code ErrorCode, msg string, details ...any) *Error {
	var d any
	if len(details) > 0 {
		d = details[0]
	}
	return &Error{Code: code, Message: msg, Details: d}
}

func NewInvalidInput(msg string) error { return newError(CodeInvalidInput, msg) }
func NewForbidden(msg string) error    { return newError(CodeForbidden, msg) }
func NewConflict(msg string) error     { return newError(CodeConflict, msg) }

func HTTPStatus(err error) int {
	var de *Error
	if !errors.As(err, &de) {
		return 500
	}
	switch de.Code {
	case CodeInvalidInput:
		return 400
	case CodeNotFound:
		return 404
	case CodeForbidden, CodeTransferNeeded:
		return 403
	case CodeConflict, CodeMissingOps, CodeAlreadyClosed:
		return 409
	default:
		return 500
	}
}
