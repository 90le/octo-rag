package shared

import "errors"

var (
	ErrDenied   = errors.New("operation is not authorized in this conversation")
	ErrInvalid  = errors.New("invalid knowledge operation")
	ErrConflict = errors.New("operation changed or is already executing; refresh before retrying")
	ErrClarify  = errors.New("clarify the missing facts before registering this issue")

	ErrRetestUnavailable     = errors.New("original question or authorized channel is unavailable for retest")
	ErrRetestIncomplete      = errors.New("retest did not produce a complete answer")
	ErrReplySource           = errors.New("no authorized original Octo message is available")
	ErrRemediationChanged    = errors.New("maintenance plan or published source changed")
	ErrQualityAnalysis       = errors.New("quality analysis could not produce verifiable evidence")
	ErrReportScheduleChanged = errors.New("report schedule changed or disabled")
	ErrSourceEvidenceDenied  = errors.New("source evidence no longer authorized")
)

// ToolArgumentError marks an invalid tool call argument error that is retryable
// by the calling model without masking real authorization denials.
type ToolArgumentError struct{ Detail string }

func (e *ToolArgumentError) Error() string { return "invalid tool arguments: " + e.Detail }
func (*ToolArgumentError) Unwrap() error   { return ErrInvalid }

// ArgumentError wraps detail as an ErrInvalid-compatible ToolArgumentError.
func ArgumentError(detail string) error { return &ToolArgumentError{Detail: detail} }

type reportAccessError string

func (e reportAccessError) Error() string { return string(e) }
func (e reportAccessError) Unwrap() error { return ErrDenied }

// ReportAccessError gives operators a field-specific, safe diagnosis.
func ReportAccessError(code string) error { return reportAccessError(code) }

// ReportErrorCode maps domain errors into bounded report delivery error codes.
func ReportErrorCode(err error) string {
	var access reportAccessError
	switch {
	case err == nil:
		return ""
	case errors.As(err, &access):
		return string(access)
	case errors.Is(err, ErrReportScheduleChanged):
		return "plan_changed"
	case errors.Is(err, ErrDenied):
		return "authorization"
	default:
		return "delivery_unconfirmed"
	}
}
