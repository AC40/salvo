package hetzner

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/hetznercloud/hcloud-go/v2/hcloud"

	"github.com/AC40/salvo/internal/provider"
)

// apiError is an error with a message for the user. The message says what
// happened and what to do. errors.Is still finds the provider error (kind)
// and the error from the Hetzner library (cause).
type apiError struct {
	msg   string
	kind  error
	cause error
}

func (e *apiError) Error() string { return e.msg }

func (e *apiError) Unwrap() []error {
	var out []error
	if e.kind != nil {
		out = append(out, e.kind)
	}
	if e.cause != nil {
		out = append(out, e.cause)
	}
	return out
}

// explain turns an error of the Hetzner library into an error for the user.
// doing completes the sentence "Salvo could not ...", for example "create
// the server salvo-dev".
func explain(err error, doing string) error {
	if err == nil {
		return nil
	}
	var done *apiError
	if errors.As(err, &done) {
		return done
	}
	switch {
	case errors.Is(err, context.Canceled):
		return &apiError{msg: "Stopped before Salvo could " + doing + ".", cause: err}
	case errors.Is(err, context.DeadlineExceeded):
		return &apiError{msg: "Salvo could not " + doing + " in time. Hetzner did not finish. Run the command again.", cause: err}
	}

	said := cloudMessage(err)
	switch status, code := statusAndCode(err); {
	// Hetzner answers some of these with the status 403, so the codes that
	// are not about the token come first.
	case code == string(hcloud.ErrorCodeRateLimitExceeded):
		return &apiError{msg: "Salvo could not " + doing + ", because this Hetzner project made too many API calls. Wait a minute and try again.", cause: err}
	case code == string(hcloud.ErrorCodeResourceLimitExceeded):
		return &apiError{msg: "Salvo could not " + doing + ", because the Hetzner project is at a limit. Hetzner says: " + said + ". Delete what you do not need, or ask for a higher limit in the Hetzner console under Limits.", cause: err}
	case status == 401 || code == string(hcloud.ErrorCodeUnauthorized):
		return &apiError{
			msg:   "Hetzner did not accept the API token, so Salvo could not " + doing + ". Hetzner says: " + said + ". Make a new token in the Hetzner console under Security > API tokens, with Read & Write permission, and connect Hetzner again.",
			kind:  provider.ErrUnauthorized,
			cause: err,
		}
	case status == 403 || code == string(hcloud.ErrorCodeForbidden) || code == "token_readonly":
		return &apiError{
			msg:   "The Hetzner API token is not allowed to " + doing + ". Hetzner says: " + said + ". Salvo needs a token with Read & Write permission. Make one in the Hetzner console under Security > API tokens and connect Hetzner again.",
			kind:  provider.ErrUnauthorized,
			cause: err,
		}
	case code == string(hcloud.ErrorCodeMaintenance):
		return &apiError{msg: "Salvo could not " + doing + ", because Hetzner does maintenance. Hetzner says: " + said + ". Try again later, or use another location.", cause: err}
	case code == string(hcloud.ErrorCodeProtected):
		return &apiError{msg: "Salvo could not " + doing + ", because the resource is protected. Hetzner says: " + said + ". Turn the protection off in the Hetzner console and try again.", cause: err}
	case code != "":
		return &apiError{msg: "Salvo could not " + doing + ". Hetzner says: " + said + ".", cause: err}
	case status != 0:
		return &apiError{msg: "Salvo could not " + doing + ". The Hetzner API answered with an error (" + said + "). Try again in a minute.", cause: err}
	}
	return &apiError{msg: "Salvo could not " + doing + ", because it could not reach the Hetzner API (" + said + "). Check the internet connection and try again.", cause: err}
}

// noCapacity makes the error that tells the engine to try another server type.
func noCapacity(err error, serverType, location string) error {
	return &apiError{
		msg:   "Hetzner has no " + serverType + " server in " + location + " right now. Hetzner says: " + cloudMessage(err) + ". Use another server type or another location.",
		kind:  provider.ErrNoCapacity,
		cause: err,
	}
}

// isNoCapacity reports whether an error from the creation of a server means
// "no stock". Hetzner reports that with the code resource_unavailable at the
// call, or with a placement error, at the call or in the action that follows.
func isNoCapacity(err error) bool {
	_, code := statusAndCode(err)
	switch code {
	case string(hcloud.ErrorCodeResourceUnavailable), string(hcloud.ErrorCodePlacementError):
		return true
	case "":
		return false
	}
	msg := strings.ToLower(cloudMessage(err))
	for _, hint := range []string{
		"out of stock", "sold out", "no capacity", "insufficient capacity", "not enough capacity",
		"currently unavailable", "resource_unavailable", "unsupported location for server type",
	} {
		if strings.Contains(msg, hint) {
			return true
		}
	}
	return false
}

// statusAndCode finds the HTTP status and the Hetzner error code in an error.
// Each is zero when the error does not have it.
func statusAndCode(err error) (int, string) {
	var apiErr hcloud.Error
	if errors.As(err, &apiErr) {
		status := 0
		if r := apiErr.Response(); r != nil && r.Response != nil {
			status = r.StatusCode
		}
		return status, string(apiErr.Code)
	}
	var actErr hcloud.ActionError
	if errors.As(err, &actErr) {
		return 0, actErr.Code
	}
	if errors.Is(err, hcloud.ErrStatusCode) {
		// An error page that is not JSON. The library puts only the status
		// number in the text.
		fields := strings.Fields(err.Error())
		if n, convErr := strconv.Atoi(fields[len(fields)-1]); convErr == nil {
			return n, ""
		}
		return 500, ""
	}
	return 0, ""
}

// cloudMessage is what Hetzner said, without the request ID that the library adds.
func cloudMessage(err error) string {
	var apiErr hcloud.Error
	if errors.As(err, &apiErr) {
		return strings.TrimRight(strings.TrimSpace(apiErr.Message), ".") + " (" + string(apiErr.Code) + ")"
	}
	var actErr hcloud.ActionError
	if errors.As(err, &actErr) {
		return strings.TrimRight(strings.TrimSpace(actErr.Message), ".") + " (" + actErr.Code + ")"
	}
	return strings.TrimRight(strings.TrimSpace(err.Error()), ".")
}
