package azure

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/runtime"

	"github.com/AC40/salvo/internal/provider"
)

// Error is a message for the user. It says what happened and what to do, and
// it never holds the raw JSON of the API. Kind is one of the errors of the
// provider package (ErrNoCapacity, ErrUnauthorized, ErrNotFound) or nil, and
// errors.Is finds it.
type Error struct {
	Message string
	// Code is the error code of Azure, for example "AllocationFailed".
	Code string
	Kind error
}

func (e *Error) Error() string { return e.Message }
func (e *Error) Unwrap() error { return e.Kind }

func userErr(kind error, msg string) error { return &Error{Message: msg, Kind: kind} }

// cloudError is what Azure says about a failed call.
type cloudError struct {
	status int
	// codes holds the error code and the codes of the nested details.
	codes   []string
	message string
}

func (c cloudError) code() string {
	if len(c.codes) == 0 {
		return ""
	}
	// The outer code is often a wrapper. The last detail names the cause.
	for i := len(c.codes) - 1; i >= 0; i-- {
		switch c.codes[i] {
		case "", "Conflict", "BadRequest", "DeploymentFailed", "ResourceDeploymentFailure", "OperationNotAllowed":
			continue
		}
		return c.codes[i]
	}
	return c.codes[0]
}

func (c cloudError) has(codes ...string) bool {
	for _, have := range c.codes {
		for _, want := range codes {
			if strings.EqualFold(have, want) {
				return true
			}
		}
	}
	return false
}

// readCloudError takes the code and the message out of an SDK error.
func readCloudError(err error) (cloudError, bool) {
	var re *azcore.ResponseError
	if !errors.As(err, &re) {
		return cloudError{}, false
	}
	c := cloudError{status: re.StatusCode}
	if re.ErrorCode != "" {
		c.codes = append(c.codes, re.ErrorCode)
	}
	if re.RawResponse != nil {
		if body, perr := runtime.Payload(re.RawResponse); perr == nil {
			codes, msg := parseErrorBody(body)
			c.codes = append(c.codes, codes...)
			c.message = msg
		}
	}
	return c, true
}

type errorBody struct {
	Code    string      `json:"code"`
	Message string      `json:"message"`
	Details []errorBody `json:"details"`
	Inner   *errorBody  `json:"innererror"`
}

// parseErrorBody reads the two shapes that Azure uses: {"error": {...}} and,
// for a failed long operation, {"status": "Failed", "error": {...}}. Some old
// calls put code and message at the top.
func parseErrorBody(body []byte) (codes []string, message string) {
	var doc struct {
		Error *errorBody `json:"error"`
		errorBody
	}
	if json.Unmarshal(body, &doc) != nil {
		return nil, ""
	}
	root := doc.Error
	if root == nil {
		root = &doc.errorBody
	}
	var walk func(e *errorBody, depth int)
	walk = func(e *errorBody, depth int) {
		if e == nil || depth > 4 {
			return
		}
		if e.Code != "" {
			codes = append(codes, e.Code)
		}
		// The deepest message is the most exact one.
		if m := strings.TrimSpace(e.Message); m != "" && !strings.HasPrefix(m, "{") {
			message = m
		} else if strings.HasPrefix(m, "{") {
			// Azure sometimes puts a second JSON document into the message.
			c2, m2 := parseErrorBody([]byte(m))
			codes = append(codes, c2...)
			if m2 != "" {
				message = m2
			}
		}
		for i := range e.Details {
			walk(&e.Details[i], depth+1)
		}
	}
	walk(root, 0)
	return codes, message
}

// Codes that mean: no stock of this size here right now, or the
// subscription may not have more of it. The engine then tries another size.
var capacityCodes = []string{
	"SkuNotAvailable",
	"AllocationFailed",
	"ZonalAllocationFailed",
	"OverconstrainedAllocationRequest",
	"OverconstrainedZonalAllocationRequest",
	"QuotaExceeded",
	"SpotQuotaExceeded",
	"LowPriorityQuotaExceeded",
	"NotAvailableForSubscription",
	"VMSizeNotSupported",
}

func isCapacity(c cloudError) bool {
	if c.has(capacityCodes...) {
		return true
	}
	m := strings.ToLower(c.message)
	// A quota error comes as OperationNotAllowed with a text about quota.
	if c.has("OperationNotAllowed", "InvalidParameter", "BadRequest", "Conflict") {
		if strings.Contains(m, "quota") {
			return true
		}
		if strings.Contains(m, "vm size") && (strings.Contains(m, "not available") || strings.Contains(m, "not supported")) {
			return true
		}
	}
	return false
}

var authCodes = []string{
	"AuthorizationFailed",
	"AuthenticationFailed",
	"InvalidAuthenticationToken",
	"ExpiredAuthenticationToken",
	"InvalidAuthenticationTokenTenant",
	"LinkedAuthorizationFailed",
	"SubscriptionNotFound",
	"InvalidSubscriptionId",
	"DisallowedOperation",
	"ReadOnlyDisabledSubscription",
}

func isAuth(c cloudError) bool {
	return c.status == http.StatusUnauthorized || c.status == http.StatusForbidden || c.has(authCodes...)
}

func isNotFound(err error) bool {
	if errors.Is(err, provider.ErrNotFound) {
		return true
	}
	c, ok := readCloudError(err)
	if !ok {
		return false
	}
	if c.status == http.StatusNotFound {
		return true
	}
	return c.has("ResourceNotFound", "ResourceGroupNotFound", "NotFound")
}

func isConflict(err error) bool {
	c, ok := readCloudError(err)
	return ok && (c.status == http.StatusConflict || c.status == http.StatusPreconditionFailed)
}

func hasCode(err error, codes ...string) bool {
	c, ok := readCloudError(err)
	return ok && c.has(codes...)
}

// translate turns an SDK error into a message for the user. action finishes
// the sentence "Azure could not ...".
func translate(err error, action string) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var own *Error
	if errors.As(err, &own) {
		return own
	}
	c, ok := readCloudError(err)
	if !ok {
		return &Error{Message: "Salvo could not reach Azure to " + action + ": " + firstLine(err.Error()) + ". Check the network connection and try again."}
	}
	code := c.code()
	said := cloudSays(c)
	switch {
	case isCapacity(c):
		return &Error{Kind: provider.ErrNoCapacity, Code: code,
			Message: "Azure has no capacity to " + action + said + " Choose another size or another region, or ask Azure for more quota."}
	case isAuth(c):
		return &Error{Kind: provider.ErrUnauthorized, Code: code,
			Message: "Azure did not allow Salvo to " + action + said + " Check that your login has the role Contributor on the subscription or on the resource group `" + GroupName + "`, and log in again with `az login` when the login is old."}
	case c.status == http.StatusNotFound:
		return &Error{Kind: provider.ErrNotFound, Code: code, Message: "Azure could not " + action + ", because the resource does not exist" + said}
	case c.has("MissingSubscriptionRegistration", "NoRegisteredProviderFound"):
		return &Error{Code: code, Message: "Azure could not " + action + ", because the subscription has not turned on this service yet" + said + " Run `salvo` again so that it prepares the subscription, or register the resource providers Microsoft.Compute and Microsoft.Network in the Azure portal."}
	case c.status == http.StatusTooManyRequests:
		return &Error{Code: code, Message: "Azure is limiting requests, so Salvo could not " + action + said + " Wait a minute and try again."}
	}
	return &Error{Code: code, Message: "Azure could not " + action + said}
}

// cloudSays is the tail of a message: what Azure said, and its error code.
// It starts with ":" or "." so that the caller can add it to a sentence.
func cloudSays(c cloudError) string {
	msg := plain(c.message)
	code := c.code()
	switch {
	case msg != "" && code != "":
		return ": " + msg + " (" + code + ")."
	case msg != "":
		return ": " + msg + "."
	case code != "":
		return " (" + code + ")."
	}
	return "."
}

// plain makes one or two sentences out of a message of Azure: one line, no
// trailing dot, no tracking IDs, not longer than a short paragraph.
func plain(msg string) string {
	msg = strings.Join(strings.Fields(msg), " ")
	// Many messages end with a link or with tracking details.
	for _, cut := range []string{" Read more about", " Please read more", " For more information", " Learn more", " See https://", " Please see https://", " Please refer to", " Tracking Id", " Activity ID", " Correlation ID", " Please note the request id"} {
		if i := strings.Index(msg, cut); i > 0 {
			msg = msg[:i]
		}
	}
	msg = strings.TrimSpace(msg)
	if len(msg) > 400 {
		msg = strings.TrimSpace(msg[:400]) + "…"
	}
	return strings.TrimRight(msg, ". ")
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return strings.TrimRight(s, ". ")
}
