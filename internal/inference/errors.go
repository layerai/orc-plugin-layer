package inference

import (
	"errors"
	"strings"

	layer "github.com/layerai/layer-go"
	"github.com/layerai/layer-go/api"
)

// Protocol error codes this plugin reports.
const (
	CodeInvalidInput = "invalid_input"
	CodeUnauthorized = "unauthorized"
	CodeForbidden    = "forbidden"
	CodeNotFound     = "not_found"
	CodeRateLimited  = "rate_limited"
	CodeUnavailable  = "unavailable"
	CodeRejected     = "rejected"
	CodeInternal     = "internal"
)

// Classified is an error in the plugin protocol's terms.
type Classified struct {
	Code         string
	Message      string
	Retryable    bool
	RetryAfterMS int
}

// Classify maps an error from the Layer SDK to a protocol error: API
// responses by status, failed runs by Layer's error_code.
func Classify(err error) Classified {
	var apiErr *layer.Error
	if errors.As(err, &apiErr) {
		c := Classified{Code: CodeUnavailable, Message: apiErr.Error(), Retryable: apiErr.Retryable(), RetryAfterMS: int(apiErr.RetryAfter.Milliseconds())}

		switch apiErr.Status {
		case 401:
			c.Code = CodeUnauthorized
			c.Message += " (check the layer credential: a Personal Access Token, pat_...)"
		case 403:
			c.Code = CodeForbidden
		case 404:
			c.Code = CodeNotFound
		case 400, 422:
			c.Code = CodeInvalidInput
		case 429:
			c.Code = CodeRateLimited
		}

		return c
	}

	var runErr *layer.RunError
	if errors.As(err, &runErr) {
		c := Classified{Code: CodeRejected, Message: runErr.Error()}

		switch {
		case runErr.Code == "BALANCE_UNAVAILABLE":
			c.Code, c.Retryable = CodeUnavailable, true
		case runErr.Code == "INSUFFICIENT_BALANCE" || runErr.Code == "USAGE_LIMIT_EXCEEDED":
			c.Code = CodeRejected
		case strings.HasSuffix(runErr.Code, "_VIOLATION") || runErr.Code == "PROMPT_INTELLECTUAL_PROPERTY" || runErr.Code == "NO_MEDIA_GENERATED":
			c.Code = CodeRejected
		case runErr.Status == string(api.InferenceStatusCancelled) || runErr.Status == string(api.InferenceStatusDeleted):
			c.Code = CodeNotFound
		}

		return c
	}

	var inputErr *InputError
	if errors.As(err, &inputErr) {
		return Classified{Code: CodeInvalidInput, Message: err.Error()}
	}

	return Classified{Code: CodeInternal, Message: err.Error()}
}
