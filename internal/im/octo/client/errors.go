package client

import (
	"errors"
	"fmt"

	"github.com/Tencent/WeKnora/internal/im/octo/format"
)

var (
	// ErrAPIUnavailable reports a transport or network failure reaching the Octo REST API.
	ErrAPIUnavailable = errors.New("octo API unavailable")
	// ErrRelayConnection reports a non-timeout socket/connection error on the Octo API.
	ErrRelayConnection = errors.New("octo connection failed")
	// ErrUnsupportedFileType reports HTTP 400 err.server.bot_api.file_type_unsupported.
	ErrUnsupportedFileType = errors.New("octo file type unsupported")
	// ErrRelayQueryFailed reports HTTP 400 err.server.bot_api.query_failed with inner 500 on GET.
	ErrRelayQueryFailed = errors.New("failed octo query")
)

// StatusError captures non-2xx HTTP status metadata without exposing raw
// response bodies or hostnames. It satisfies format.WafErrorLike.
type StatusError struct {
	Status       int
	ContentType  string
	OfficialCode string
	BodyIsHTML   bool
}

// Error formats the HTTP status code without leaking response bodies.
func (e *StatusError) Error() string {
	return fmt.Sprintf("octo API returned HTTP %d", e.Status)
}

// HTTPStatus returns the HTTP response status code.
func (e *StatusError) HTTPStatus() int {
	if e == nil {
		return 0
	}
	return e.Status
}

// HTTPContentType returns the response Content-Type header value.
func (e *StatusError) HTTPContentType() string {
	if e == nil {
		return ""
	}
	return e.ContentType
}

// OfficialErrorCode returns the parsed official Octo error code, if any.
func (e *StatusError) OfficialErrorCode() string {
	if e == nil {
		return ""
	}
	return e.OfficialCode
}

// HasHTMLBody reports whether the bounded response body sniffed as HTML.
func (e *StatusError) HasHTMLBody() bool {
	if e == nil {
		return false
	}
	return e.BodyIsHTML
}

// IsOfficialBusiness403 reports whether e is an official Octo JSON 403 error
// that must always fail closed.
func (e *StatusError) IsOfficialBusiness403() bool {
	return format.IsOfficialBusiness403(e)
}

// IsWafBlockSignal reports whether e represents an intermediate non-official or
// HTML WAF 403 block.
func (e *StatusError) IsWafBlockSignal() bool {
	return format.IsWafBlockSignal(e)
}
